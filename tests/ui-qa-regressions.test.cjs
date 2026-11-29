const test = require('node:test');
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const { resolve } = require('node:path');
const { runInNewContext } = require('node:vm');

const readWeb = name => readFileSync(resolve(__dirname, '../web/' + name), 'utf8');

const userSettingsCss = readWeb('user-settings.css');
const overridesCss = readWeb('overrides.css');
const workspaceCss = readWeb('workspace.css');
const wowCss = readWeb('wow.css');
const indexHtml = readWeb('index.html');
const appJs = readWeb('app.js');
const wowJs = readWeb('wow.js');
const operationsJs = readWeb('operations.js');
const analyticsJs = readWeb('analytics.js');
const dashboardsJs = readWeb('dashboards.js');
const optimizationJs = readWeb('optimization.js');
const knowledgeJs = readWeb('knowledge-lifecycle.js');
const slaJs = readWeb('sla-notifications.js');
const ticketFieldsJs = readWeb('ticket-fields.js');

function makeMockNode(id = '') {
  const classes = new Set();
  const node = {
    id,
    tagName: 'DIV',
    value: id === '#pilot-volume-slider' ? '5000' : '',
    textContent: '',
    innerHTML: '',
    hidden: false,
    disabled: false,
    checked: false,
    inert: false,
    readOnly: false,
    dataset: {},
    listeners: {},
    children: [],
    options: [],
    selectedOptions: [],
    elements: new Proxy({}, {
      get(target, prop) {
        if (prop === Symbol.iterator) {
          return function* () {
            for (const val of Object.values(target)) yield val;
          };
        }
        if (!(prop in target)) {
          target[prop] = { name: String(prop), value: '', checked: false, readOnly: false, innerHTML: '' };
        }
        return target[prop];
      }
    }),
    classList: {
      add: c => classes.add(c),
      remove: c => classes.delete(c),
      contains: c => classes.has(c),
      toggle: (c, force) => {
        const next = force ?? !classes.has(c);
        if (next) classes.add(c);
        else classes.delete(c);
        return next;
      }
    },
    addEventListener(name, fn) { (this.listeners[name] ||= []).push(fn); },
    reset() {},
    replaceChildren() { this.children = []; this.innerHTML = ''; },
    append(...items) { this.children.push(...items); },
    prepend(...items) { this.children.unshift(...items); },
    insertBefore(item) { this.children.push(item); },
    before() {},
    remove() {},
    closest() { return null; },
    querySelector() { return null; },
    querySelectorAll() { return []; }
  };
  return node;
}

function runWow({ fetchImpl, support = {}, demoButtons = [] } = {}) {
  const nodes = new Map();
  const get = sel => {
    if (!nodes.has(sel)) nodes.set(sel, makeMockNode(sel));
    return nodes.get(sel);
  };
  let liveDemoButtons = demoButtons;
  const context = {
    window: {
      FlowOpsSupport: {
        identity: () => 'u-1',
        generation: () => 1,
        currentUser: () => ({ id: 'u-1', email: 'student@fa.ru', role: 'employee' }),
        csrfToken: () => 'csrf-tok',
        notify() {},
        switchDemoSession: async () => true,
        request: async () => ({}),
        ...support
      }
    },
    document: {
      querySelector: get,
      querySelectorAll: sel => (sel === '[data-demo-email]' ? liveDemoButtons : []),
      createElement: tag => makeMockNode(tag)
    },
    fetch: fetchImpl || (async () => ({ ok: false, status: 404, json: async () => ({}) })),
    Intl,
    Math
  };
  runInNewContext(wowJs, context);
  return {
    api: context.window.FlowOpsWow,
    get,
    setLiveDemoButtons(list) { liveDemoButtons = list; }
  };
}

test('QA-04: Dark mode <select> CSS preserves single non-repeating chevron', () => {
  // user-settings.css must use background-color (not shorthand background:) on select
  assert.match(userSettingsCss, /\[data-theme="dark"\]\s*:is\(input,textarea,select\)\{background-color:#132432!important/);
  assert.ok(!/\[data-theme="dark"\]\s*:is\(input,textarea,select\)\{[^}]*background:#/.test(userSettingsCss));

  // overrides.css must pin repeat/position/size on dark mode select:not([multiple])
  const darkSelectRule = overridesCss.match(/\[data-theme="dark"\]\s*select:not\(\[multiple\]\)\{([^}]+)\}/);
  assert.ok(darkSelectRule, 'Missing [data-theme="dark"] select:not([multiple]) rule in overrides.css');
  assert.match(darkSelectRule[1], /background-repeat:no-repeat!important/);
  assert.match(darkSelectRule[1], /background-position:right 12px center!important/);
  assert.match(darkSelectRule[1], /background-size:16px 16px!important/);

  // workspace.css must not use shorthand background:#101e2a on dark mode select rules
  assert.ok(!/\[data-theme=dark\][^{]*select[^{]*\{[^}]*background:#101e2a/.test(workspaceCss));
});

test('QA-05: Dark mode text inside expanded queue/RAG panels has high-contrast rules', () => {
  assert.match(
    userSettingsCss,
    /\[data-theme="dark"\]\s*:is\(\.rag-box,\.rag-mini,\.operator-reply\.existing,\.support-reply,\.next-action\)\s*:is\(p,li,div,span,strong,b\)\{color:#e0edf7\}/
  );
  assert.match(userSettingsCss, /\[data-theme="dark"\][^{]*a:not\(\.primary-button\)[^{]*\{color:#7ed6dc\}/);
});

test('QA-07: Demo Role Switcher re-enables both pre-render and post-render buttons and resets on auth gate', async () => {
  const preBtn = { disabled: false };
  const postBtn = { disabled: true };
  let switcherBarButtons = [];
  const h = runWow({
    demoButtons: [preBtn],
    fetchImpl: async url => {
      if (url === '/api/v1/demo/accounts') {
        return {
          ok: true,
          json: async () => ({
            enabled: true,
            workspace_name: 'Финансовый университет',
            accounts: [
              { email: 'student@fa.ru', role: 'employee', label: 'Студент', name: 'Иван' },
              { email: 'admin@fa.ru', role: 'admin', label: 'Админ', name: 'Мария' }
            ]
          })
        };
      }
      if (url === '/api/v1/demo/switch') {
        // Simulate re-render replacing DOM buttons while switch is in flight
        h.setLiveDemoButtons([postBtn]);
        return {
          ok: true,
          json: async () => ({ user: { id: 'adm-1', email: 'admin@fa.ru', role: 'admin', display_name: 'Мария' } })
        };
      }
      return { ok: false, status: 404, json: async () => ({}) };
    }
  });
  const bar = h.get('#demo-role-switcher');
  bar.querySelectorAll = () => switcherBarButtons;

  await h.api.loadDemoAccounts();
  switcherBarButtons = [{ disabled: true }];
  const ok = await h.api.switchDemoAccount('admin@fa.ru', 'Админ');
  assert.equal(ok, true);
  assert.equal(preBtn.disabled, false, 'Pre-render button snapshot must be re-enabled');
  assert.equal(postBtn.disabled, false, 'Post-render DOM button must be re-enabled');
  assert.equal(switcherBarButtons[0].disabled, false, 'Rendered switcher button must be enabled when not switching');

  // Auth gate / logout (syncDemoSwitcher(null)) must re-enable buttons even if disabled
  postBtn.disabled = true;
  h.api.syncDemoSwitcher(null);
  assert.equal(postBtn.disabled, false);
  assert.equal(bar.hidden, true);
});

test('QA-06: Workflow SVG DAG orders steps topologically with Russian titles and zero right-edge clipping', () => {
  const { api } = runWow();
  const nodes = [
    { id: 'end', kind: 'end', title: 'Согласование командировки завершено', after: ['notify_final'] },
    { id: 'approve_accounting', kind: 'approve', title: 'Согласование бухгалтерии (бюджет и аванс)', after: ['start'] },
    { id: 'notify_final', kind: 'notify', title: 'Уведомление о готовности приказа и выдаче аванса', after: ['approve_manager', 'approve_accounting'] },
    { id: 'start', kind: 'start', title: 'Старт', after: [] },
    { id: 'approve_manager', kind: 'approve', title: 'Согласование руководителя подразделения', after: ['start'] }
  ];
  const stepStates = new Map([
    ['start', { state: 'done' }],
    ['approve_manager', { state: 'waiting' }],
    ['approve_accounting', { state: 'waiting' }],
    ['notify_final', { state: 'pending' }],
    ['end', { state: 'pending' }]
  ]);

  const html = api.renderWorkflowDAG(nodes, stepStates);
  assert.ok(html.includes('workflow-dag-scroll'));
  assert.match(html, /viewBox="0 0 (\d+) (\d+)"/);
  const vb = html.match(/viewBox="0 0 (\d+) (\d+)"/);
  assert.ok(html.includes(`style="width:100%;height:auto;max-width:${vb[1]}px;display:block"`));
  assert.ok(html.includes('Согласование руководителя'));
  assert.ok(html.includes('Согласование бухгалтерии'));

  // Extract coordinates in rendered order: start (col 0) < parallel branches (col 1) < notify (col 2) < end (col 3)
  const xs = [...html.matchAll(/transform="translate\((\d+(?:\.\d+)?),(\d+(?:\.\d+)?)\)"/g)].map(m => [Number(m[1]), Number(m[2])]);
  assert.equal(xs.length, 5);
  assert.ok(xs[0][0] < xs[1][0], 'Start must be left of parallel branches');
  assert.equal(xs[1][0], xs[2][0], 'Parallel branches must share same X column');
  assert.notEqual(xs[1][1], xs[2][1], 'Parallel branches must stack vertically');
  assert.ok(xs[3][0] > xs[1][0], 'Notify must be right of parallel branches');
  assert.ok(xs[4][0] > xs[3][0], 'End must be rightmost');

  // Verify operations.js resolveRunNodes & resolveRunTitle defensive fallback on alphabetical steps
  const opsCtx = {
    window: { FlowOpsSupport: { identity: () => 'u1', generation: () => 1, request: async () => [] } },
    document: { readyState: 'loading', querySelector: makeMockNode, querySelectorAll: () => [], addEventListener() {} },
    Intl, structuredClone, URLSearchParams, setTimeout, clearTimeout
  };
  runInNewContext(operationsJs, opsCtx);
  const { resolveRunNodes, resolveRunTitle } = opsCtx.window.FlowOpsOperations;
  const fallbackNodes = resolveRunNodes({
    definition_id: 'wf_business_trip',
    steps: [
      { id: 'approve_accounting', state: 'waiting' },
      { id: 'end', state: 'pending' },
      { id: 'start', state: 'done' }
    ]
  }, new Map());
  assert.equal(fallbackNodes[0].id, 'start');
  assert.equal(fallbackNodes[fallbackNodes.length - 1].id, 'end');
  assert.equal(
    resolveRunTitle({ definition_id: 'wf_business_trip', definition: { name: 'Согласование служебной командировки' } }, new Map()),
    'Согласование служебной командировки'
  );
});

test('QA-11: Process Mining SVG Map counts IT -> Academic -> IT x3 as 3 loops (not 6), orders IT left of Academic, and auto-loads on open', async () => {
  const { api } = runWow();
  const html = api.renderProcessRouteMap([
    { path: 'IT → Academic → IT', tickets: 3, loops: 3 }
  ]);
  assert.ok(html.includes('Циклических возвратов: 3'), 'Must report 3 cyclic returns, not double-counted 6');
  assert.ok(!html.includes('Циклических возвратов: 6'));
  assert.ok(html.includes('ДЦТ (IT)'), 'IT node must have Russian label');
  assert.ok(html.includes('Учебный офис'), 'Academic node must have Russian label');

  const forwardEdges = [...html.matchAll(/class="pm-edge pm-edge-forward"/g)];
  const loopEdges = [...html.matchAll(/class="pm-edge pm-edge-loop"/g)];
  assert.equal(forwardEdges.length, 1, 'IT -> Academic must be a forward teal edge');
  assert.equal(loopEdges.length, 1, 'Only Academic -> IT must be a red cyclic return');
  assert.ok(html.includes('↻ 3'));

  // IT must be placed strictly to the left of Academic
  const itMatch = html.match(/data-node-code="IT" transform="translate\((\d+(?:\.\d+)?),/);
  const acMatch = html.match(/data-node-code="Academic" transform="translate\((\d+(?:\.\d+)?),/);
  assert.ok(itMatch && acMatch);
  assert.ok(Number(itMatch[1]) < Number(acMatch[1]), `Expected IT (${itMatch[1]}) left of Academic (${acMatch[1]})`);

  // Opening process-analytics must auto-fetch default 30-day period
  const requested = [];
  const nodes = new Map();
  const get = sel => {
    if (!nodes.has(sel)) nodes.set(sel, makeMockNode(sel));
    return nodes.get(sel);
  };
  const opsCtx = {
    window: {
      FlowOpsSupport: {
        identity: () => 'u1',
        generation: () => 1,
        request: async url => {
          requested.push(url);
          return { tickets: 3, observed_creation_tickets: 3, loop_tickets: 3, waiting_seconds: 120, measured_work_seconds: 60, stages: [], routes: [{ path: 'IT → Academic → IT', tickets: 3, loops: 3, calendar_mean_seconds: 120, measured_work_mean_seconds: 60 }], comparison: [], limitations: [] };
        }
      },
      FlowOpsWow: api
    },
    document: { readyState: 'loading', querySelector: get, querySelectorAll: () => [], addEventListener() {} },
    Intl, structuredClone, URLSearchParams, setTimeout, clearTimeout, Date
  };
  runInNewContext(operationsJs, opsCtx);
  await opsCtx.window.FlowOpsOperations.refresh('process-analytics');
  assert.equal(requested.length, 1);
  assert.match(requested[0], /^\/api\/analytics\/processes\?/);
  assert.ok(get('#process-analytics-result').innerHTML.includes('Циклических возвратов: 3'));
  assert.match(workspaceCss, /#process-analytics-form>button\[type=submit\]\{[^}]*align-self:end/);
});

test('QA-15: AI Trace heuristic fallback does not claim grounded AI selection', () => {
  const { api } = runWow();
  const fallbackHtml = api.renderAITrace({
    id: 10,
    ai_trace: {
      provider: 'local',
      model: 'heuristic',
      grounded_mode: false,
      pii_masked_count: 1,
      pii_masked_types: ['EMAIL'],
      source_title: 'Подключение к Wi-Fi',
      regulation_steps: [{ id: 's1', text: 'Проверьте логин', selected: true }]
    }
  });
  assert.ok(!fallbackHtml.includes('0% галлюцинаций'));
  assert.ok(!fallbackHtml.includes('выбрано ИИ → склеено сервером дословно'));
  assert.ok(fallbackHtml.includes('Локальный регламент'));
  assert.ok(fallbackHtml.includes('Резервный режим (полный текст регламента)'));

  // Even if grounded_mode is true while model is heuristic, stay honest
  const heuristicTrue = api.renderAITrace({
    id: 11,
    ai_trace: { model: 'heuristic', grounded_mode: true, regulation_steps: [{ id: 's1', text: 'Шаг', selected: true }] }
  });
  assert.ok(!heuristicTrue.includes('0% галлюцинаций'));
  assert.ok(!heuristicTrue.includes('выбрано ИИ → склеено сервером дословно'));
});

test('QA-16 & QA-20: Operations editors auto-select first item and auto-refresh reports after manual run', async () => {
  const nodes = new Map();
  const get = sel => {
    if (!nodes.has(sel)) nodes.set(sel, makeMockNode(sel));
    return nodes.get(sel);
  };
  const timers = [];
  const notifications = [];
  const calls = [];
  const ctx = {
    window: {
      FlowOpsSupport: {
        identity: () => 'admin',
        generation: () => 1,
        notify: msg => notifications.push(msg),
        request: async (url, opts) => {
          calls.push({ url, method: opts?.method || 'GET' });
          if (url === '/api/v1/workflows') return [{ id: 'wf_business_trip', name: 'Согласование служебной командировки', active: true, timeout_minutes: 1440, nodes: [{ id: 'start', kind: 'start', after: [] }, { id: 'end', kind: 'end', after: ['start'] }] }];
          if (url === '/api/v1/organization/directory') return { members: [] };
          if (url === '/api/v1/assets') return [{ id: 'a1', name: 'Ауд. 405 — Проектор Epson', kind: 'projector', active: true, url: 'https://flowops.ruka.me/?asset=a1' }];
          if (url === '/api/v1/organization/units') return [];
          if (url === '/api/analytics/reports') return { schedules: [{ id: 'rep1', name: 'Еженедельный отчёт', format: 'csv', period_days: 30, interval_days: 7, active: true }], artifacts: [] };
          if (url === '/api/analytics/reports/rep1/run') return { queued: true };
          return {};
        }
      }
    },
    document: {
      readyState: 'complete',
      querySelector: get,
      querySelectorAll: () => [],
      createElement: tag => {
        const el = makeMockNode(tag);
        el.querySelector = () => makeMockNode('sub');
        return el;
      },
      addEventListener() {}
    },
    Intl, structuredClone, URLSearchParams, Date,
    setTimeout: (fn, ms) => { timers.push({ fn, ms }); return timers.length; },
    clearTimeout: () => {}
  };
  runInNewContext(operationsJs, ctx);

  await ctx.window.FlowOpsOperations.refresh('workflows');
  assert.equal(get('#workflow-editor').elements['workflow-name'].value, 'Согласование служебной командировки');

  await ctx.window.FlowOpsOperations.refresh('assets');
  assert.equal(get('#asset-editor').elements['asset-name'].value, 'Ауд. 405 — Проектор Epson');
  assert.ok(get('#asset-preview').innerHTML.includes('/api/v1/assets/a1/qr'));

  await ctx.window.FlowOpsOperations.refresh('reports');
  assert.equal(get('#report-editor').elements['report-name'].value, 'Еженедельный отчёт');
  assert.equal(get('#report-run').disabled, false);

  // Trigger manual run and verify toast + automatic 1500ms & fallback 2500ms refresh timers
  get('#report-run').onclick();
  await new Promise(resolve => setImmediate(resolve));
  await new Promise(resolve => setImmediate(resolve));
  assert.ok(notifications.some(m => m.includes('Список обновится автоматически')));
  assert.ok(timers.some(t => t.ms === 1500), 'Expected 1500ms delayed report refresh timer');

  // Execute the 1500ms timer when artifacts count hasn't increased yet -> schedules 2500ms follow-up (4000ms total)
  await timers.find(t => t.ms === 1500).fn();
  assert.ok(timers.some(t => t.ms === 2500), 'Expected 2500ms follow-up refresh timer when artifacts unchanged');

  // Verify "New" buttons clear selection cleanly
  get('#workflow-new').onclick();
  assert.equal(get('#workflow-editor-list').value, '');
  assert.equal(get('#workflow-editor').elements['workflow-name'].value, '');
  get('#asset-new').onclick();
  assert.equal(get('#asset-editor-list').value, '');
  assert.equal(get('#asset-editor').elements['asset-name'].value, '');
  get('#report-new').onclick();
  assert.equal(get('#report-editor-list').value, '');
  assert.equal(get('#report-editor').elements['report-name'].value, '');
});

test('QA-21: Pilot Scaling Calculator reads economic_assumptions.baseline_minutes', () => {
  const { api } = runWow();
  const res = api.computePilotMetrics(5000, {
    metrics: {
      deflection: { value: 50 },
      active_hours: { value: 0, sample_size: 0 }
    },
    economic_assumptions: { baseline_minutes: 18 }
  });
  assert.equal(res.handlingMinutes, 18);
  assert.equal(res.autoTickets, 2500);
  assert.equal(res.freedHours, 750);
});

test('QA-17, QA-19 & QA-22: Russian labels, ru-RU numbers, KB selects, SLA levels, closed ticket attachments, skip-link & CSP', async () => {
  // Analytics ru-RU comma formatting & Russian labels + duplicate chart hiding
  const anNodes = new Map();
  const anGet = sel => { if (!anNodes.has(sel)) anNodes.set(sel, makeMockNode(sel)); return anNodes.get(sel); };
  const anCtx = {
    window: {
      FlowOpsSupport: { identity: () => 'u1', generation: () => 1, request: async () => ({}) },
      FlowOpsDashboards: { hasDepartmentChart: () => true }
    },
    document: { readyState: 'loading', querySelector: anGet, querySelectorAll: () => [], createElement: tag => makeMockNode(tag), addEventListener() {} },
    Intl, URLSearchParams, Date, setTimeout, clearTimeout
  };
  runInNewContext(analyticsJs, anCtx);
  assert.equal(anCtx.window.FlowOpsAnalytics.format({ value: 2058, unit: 'seconds' }), '34,3 мин');
  assert.equal(anCtx.window.FlowOpsAnalytics.format({ value: 510, unit: 'seconds' }), '8,5 мин');
  anCtx.window.FlowOpsAnalytics.syncDuplicateCharts();
  assert.equal(anGet('#analytics-departments-section').hidden, true);
  assert.equal(anGet('#analytics-channels-section').classList.contains('analytics-wide'), true);

  // SLA notifications level mapping & link styling
  const slaNodes = new Map();
  const slaGet = sel => { if (!slaNodes.has(sel)) slaNodes.set(sel, makeMockNode(sel)); return slaNodes.get(sel); };
  const slaCtx = {
    window: {
      FlowOpsSupport: {
        identity: () => 'u1',
        generation: () => 1,
        request: async () => [{ ticket_id: 14, kind: 'breach_resolution', level_id: 'esc_l1', created_at: '2026-11-28T10:00:00Z' }]
      }
    },
    document: { querySelector: slaGet },
    Date
  };
  runInNewContext(slaJs, slaCtx);
  await slaCtx.window.FlowOpsNotifications.refresh();
  const slaHtml = slaGet('#sla-notifications-list').innerHTML;
  assert.ok(slaHtml.includes('Эскалация уровня 1'));
  assert.ok(!slaHtml.includes('esc_l1'));
  assert.ok(slaHtml.includes('class="ticket-inline-link"'));

  // Knowledge lifecycle: Russian department name, department <select> with custom code preservation, real member name
  const kbNodes = new Map();
  const kbGet = sel => { if (!kbNodes.has(sel)) kbNodes.set(sel, makeMockNode(sel)); return kbNodes.get(sel); };
  const kbCtx = {
    window: {
      FlowOpsSupport: {
        identity: () => 'u1',
        generation: () => 1,
        role: () => 'admin',
        currentUser: () => ({ id: 'u-admin', display_name: 'Елена Соколова' }),
        departments: () => ({ IT: 'Дирекция цифровых технологий', HR: 'Управление кадрового обеспечения' }),
        departmentCodes: () => ['IT', 'HR', 'General'],
        request: async url => {
          if (url.includes('/organization/directory')) {
            return { members: [{ id: 'u-admin', name: 'Елена Соколова', role: 'admin' }, { id: 'u-emp', name: 'Иван Петров', role: 'employee' }] };
          }
          return {
            items: [{ id: 'kb-1', state: 'published', revision: 2, published_revision: 2, document: { title: 'Wi-Fi', department: 'IT', owner_id: 'u-emp', keywords: ['wifi'], content: 'Текст', sources: [] } }],
            has_more: false
          };
        }
      }
    },
    document: { readyState: 'loading', querySelector: kbGet, querySelectorAll: () => [], addEventListener() {} },
    structuredClone, URLSearchParams, Date, setTimeout, clearTimeout
  };
  const kbInjected = knowledgeJs.replace(/\}\)\(\);\s*$/, 'window.__kbTest = { edit };\n})();');
  runInNewContext(kbInjected, kbCtx);
  await kbCtx.window.FlowOpsKnowledge.refresh();
  assert.ok(kbGet('#kb-article-list').innerHTML.includes('Дирекция цифровых технологий'));
  kbCtx.window.__kbTest.edit({
    id: 'kb-custom', state: 'draft', revision: 1,
    document: { title: 'Тест', department: 'CustomLab', owner_id: 'u-emp', keywords: [], content: 'Текст', sources: [] }
  });
  assert.ok(kbGet('[name="kb-department"]').innerHTML.includes('value="CustomLab"'));
  assert.ok(kbGet('[name="kb-owner"]').innerHTML.includes('Иван Петров'));
  assert.ok(!kbGet('[name="kb-owner"]').innerHTML.includes('Сохранённый ответственный'));

  // Closed ticket hides "Вложения" wrapper when attachments.length === 0
  const createdWidgets = [];
  const makeTFEl = tag => {
    const el = makeMockNode(tag);
    el.isConnected = true;
    Object.defineProperty(el, 'innerHTML', {
      get() { return this._h || ''; },
      set(v) {
        this._h = v;
        if (v.includes('data-files')) {
          const filesEl = makeMockNode('ul');
          const statusEl = makeMockNode('p');
          const uploadEl = makeMockNode('input');
          const clipEl = makeMockNode('button');
          this.querySelector = s => ({ '[data-files]': filesEl, '[data-status]': statusEl, '[data-upload]': uploadEl, '.attachment-clip': clipEl }[s] || null);
        } else if (v.includes('data-fields-status')) {
          const map = { '[data-fields-status]': makeMockNode('p'), '[data-fields]': makeMockNode('form'), '[data-meta-container]': makeMockNode('div'), '[data-asset-summary]': makeMockNode('div') };
          this.querySelector = s => map[s] || null;
        }
      }
    });
    if (tag === 'div') createdWidgets.push(el);
    return el;
  };
  const tfCtx = {
    window: {
      FlowOpsSupport: {
        identity: () => 'emp-1',
        generation: () => 1,
        role: () => 'employee',
        request: async path => (path.endsWith('/attachments') ? [] : path.endsWith('/fields') ? { revision: 1, values: {}, metadata: {} } : { fields: [], members: [], units: [] })
      }
    },
    document: { createElement: makeTFEl, querySelectorAll: () => [] }
  };
  runInNewContext(ticketFieldsJs, tfCtx);
  const container = makeMockNode('section');
  await tfCtx.window.FlowOpsTicketFields.attach(container, { id: 99, status: 'closed' });
  const attachWidget = createdWidgets.find(w => w.className === 'ticket-attachments');
  assert.ok(attachWidget);
  assert.equal(attachWidget.hidden, true, 'Closed ticket with 0 attachments must hide .ticket-attachments');

  // Visual polish & CSP hygiene
  assert.match(workspaceCss, /\.skip-link:focus-visible\{top:12px\}/);
  assert.ok(!/\.skip-link:focus\{/.test(workspaceCss));
  assert.ok(indexHtml.includes('placeholder="imap.mail.ru:993 / smtp.mail.ru:465"'));
  assert.ok(indexHtml.includes('<select name="kb-department"'));
  assert.ok(optimizationJs.includes('class="secondary-button" href="/settings/knowledge"'));
  assert.ok(appJs.includes('Авансовый отчёт после служебной командировки — какие документы приложить?'));
  assert.ok(appJs.includes('me?.user?.active_channels'));
  assert.ok(!/<[^>]+on(?:click|change|submit|input|load|error)=/i.test(indexHtml));
  for (const [name, src] of [['wow.js', wowJs], ['operations.js', operationsJs], ['analytics.js', analyticsJs], ['dashboards.js', dashboardsJs], ['optimization.js', optimizationJs], ['knowledge-lifecycle.js', knowledgeJs], ['sla-notifications.js', slaJs], ['ticket-fields.js', ticketFieldsJs]]) {
    assert.ok(!/\bon(?:click|change|submit|input)=["']/i.test(src), `Inline HTML event handler found in ${name}`);
  }
});

test('Round 2 Polish: /settings/knowledge table prevents right-edge clipping and /settings/api-check uses FinUniversity presets', () => {
  // 5a: Knowledge table wraps long department/title cells and keeps horizontal overflow container
  assert.match(workspaceCss, /#knowledge-review\s+\.table-wrap\s*\{[^}]*overflow-x:\s*auto[^}]*max-width:\s*100%/);
  assert.match(workspaceCss, /#knowledge-review\s+\.keys-table\s*\{[^}]*table-layout:\s*fixed/);
  assert.match(workspaceCss, /#knowledge-review\s+\.keys-table\s+th,\s*#knowledge-review\s+\.keys-table\s+td\s*\{[^}]*white-space:\s*normal[^}]*word-break:\s*break-word/);

  // 5b: API-check simulator defaults & 3 FinUniversity scenario presets with styled pills (light & dark)
  assert.ok(!indexHtml.includes('client@company.ru'), 'Old generic sender default must be removed');
  assert.ok(!indexHtml.includes('Лежит сервер!'), 'Old hoster outage subject default must be removed');
  assert.ok(!indexHtml.includes('Авария хостера'), 'Old hoster preset label must be removed');
  assert.ok(!appJs.includes('client@company.ru'), 'Old generic sender in setIngestDemo must be removed');
  assert.ok(!appJs.includes('Лежит сервер!'), 'Old hoster subject in setIngestDemo must be removed');
  assert.ok(!appJs.includes('VPS-сервер в кластере NL-1'), 'Old VPS preset body must be removed');

  assert.ok(indexHtml.includes('value="student@fa.demo"'));
  assert.ok(indexHtml.includes('value="Не работает FA-WiFi в ауд. 405"'));
  assert.ok(indexHtml.includes('class="ingest-presets"'));
  assert.ok(indexHtml.includes('class="secondary-button ingest-preset" data-ingest-demo="hoster">Проблема с FA-WiFi</button>'));
  assert.ok(indexHtml.includes('class="secondary-button ingest-preset" data-ingest-demo="bot">Тот же вопрос из Telegram</button>'));
  assert.ok(indexHtml.includes('class="secondary-button ingest-preset" data-ingest-demo="billing">Авансовый отчёт по командировке</button>'));

  assert.match(workspaceCss, /#channels\s+\.ingest-presets\s*\{[^}]*display:\s*flex[^}]*flex-wrap:\s*wrap/);
  assert.match(workspaceCss, /#channels\s+\.ingest-preset\s*\{[^}]*border-radius:\s*999px/);
  assert.match(userSettingsCss, /\[data-theme="dark"\]\s+#channels\s+\.ingest-preset\{/);
});
