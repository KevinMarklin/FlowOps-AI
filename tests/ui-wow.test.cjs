const test = require('node:test');
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const { resolve } = require('node:path');
const { runInNewContext } = require('node:vm');

const wowSource = readFileSync(resolve(__dirname, '../web/wow.js'), 'utf8');

function wowHarness({ fetchImpl, support = {} } = {}) {
  const nodes = new Map();
  const makeNode = id => {
    const el = {
      id,
      value: id === '#pilot-volume-slider' ? '5000' : '',
      textContent: '',
      innerHTML: '',
      hidden: true,
      disabled: false,
      dataset: {},
      listeners: {},
      children: [],
      addEventListener(name, fn) { (this.listeners[name] ||= []).push(fn); },
      replaceChildren() { this.children = []; this.innerHTML = ''; },
      querySelector() { return null; },
      querySelectorAll() { return []; }
    };
    return el;
  };
  const get = selector => {
    if (!nodes.has(selector)) nodes.set(selector, makeNode(selector));
    return nodes.get(selector);
  };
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
      querySelectorAll: () => [],
      createElement: tag => makeNode(tag)
    },
    fetch: fetchImpl || (async () => ({ ok: false, status: 404, json: async () => ({}) })),
    Intl,
    Math
  };
  runInNewContext(wowSource, context);
  return { api: context.window.FlowOpsWow, get, context };
}

test('AI Decision Trace renders PII Shield, highlighted masked tokens, evidence steps, and escapes XSS', () => {
  const { api } = wowHarness();

  // Graceful degradation when ai_trace is absent
  assert.equal(api.renderAITrace({ id: 1 }), '');

  const html = api.renderAITrace({
    id: 42,
    ai_trace: {
      provider: 'Yandex AI Studio',
      model: 'aliceai-llm',
      latency_ms: 1140,
      data_logging_disabled: true,
      pii_masked_count: 2,
      pii_masked_types: ['PERSON', 'PHONE'],
      masked_input_preview: 'Я [PERSON_1], тел. [PHONE_1]. <script>alert(1)</script> Не работает FA-WiFi',
      source_title: 'Подключение к FA-WiFi',
      grounded_mode: true,
      regulation_steps: [
        { id: 's1', text: 'Перезагрузите Wi-Fi адаптер', selected: false, skipped_reason: 'already_tried' },
        { id: 's2', text: 'Удалите профиль FA-WiFi и переподключитесь', selected: true },
        { id: 's3', text: 'Обратитесь в ауд. 204', selected: false }
      ]
    }
  });

  assert.ok(html.includes('<details class="ai-trace-card"'));
  assert.ok(html.includes('Замаскировано ПДн: 2 · 0 ПДн передано в облако · x-data-logging-enabled: false'));
  assert.ok(html.includes('<mark class="pii-token">[PERSON_1]</mark>'));
  assert.ok(html.includes('<mark class="pii-token">[PHONE_1]</mark>'));
  assert.ok(!html.includes('<script>alert(1)</script>'));
  assert.ok(html.includes('&lt;script&gt;alert(1)&lt;/script&gt;'));
  assert.ok(html.includes('выбрано ИИ → склеено сервером дословно'));
  assert.ok(html.includes('пропущен: уже проверено сотрудником'));
  assert.ok(html.includes('Остальные пункты регламента (1)'));
  assert.ok(html.includes('Yandex AI Studio'));
  assert.ok(html.includes('aliceai-llm'));
  assert.ok(html.includes('Подключение к FA-WiFi'));
});

test('SVG Workflow DAG lays out parallel branches in the same column and colors step states', () => {
  const { api } = wowHarness();
  const nodes = [
    { id: 'start', kind: 'start', title: 'Старт', after: [] },
    { id: 'it', kind: 'task', title: 'Проверка ИТ', after: ['start'] },
    { id: 'sec', kind: 'approve', title: 'Согласование ИБ', after: ['start'] },
    { id: 'end', kind: 'end', title: 'Готово', after: ['it', 'sec'] }
  ];
  const stepStates = new Map([
    ['start', { state: 'done' }],
    ['it', { state: 'waiting' }],
    ['sec', { state: 'failed', error: 'timeout' }],
    ['end', { state: 'pending' }]
  ]);

  const svg = api.renderWorkflowDAG(nodes, stepStates);
  assert.ok(svg.includes('<svg class="dag-svg"'));
  assert.ok(svg.includes('dag-node-done'));
  assert.ok(svg.includes('dag-node-active'));
  assert.ok(svg.includes('dag-node-failed'));
  assert.ok(svg.includes('dag-node-pending'));

  // Parallel nodes 'it' and 'sec' must share the exact same X coordinate (same topological layer)
  const transforms = [...svg.matchAll(/transform="translate\((\d+(?:\.\d+)?),(\d+(?:\.\d+)?)\)"/g)].map(m => [Number(m[1]), Number(m[2])]);
  assert.equal(transforms.length, 4);
  assert.equal(transforms[1][0], transforms[2][0], 'Parallel steps should be stacked in the same column');
  assert.notEqual(transforms[1][1], transforms[2][1], 'Parallel steps should have distinct Y coordinates');
  assert.ok(transforms[3][0] > transforms[1][0], 'End step should appear to the right of parallel branches');
});

test('SVG Process Route Map highlights cyclic handoff loops in red', () => {
  const { api } = wowHarness();
  const html = api.renderProcessRouteMap([
    { path: 'Intake → IT → Academic → IT', tickets: 8, loops: 8 },
    { path: 'Intake → IT', tickets: 15, loops: 0 }
  ]);
  assert.ok(html.includes('<svg class="dag-svg process-map-svg"'));
  assert.ok(html.includes('pm-edge-forward'));
  assert.ok(html.includes('pm-edge-loop'));
  assert.ok(html.includes('Циклических возвратов: 8'));
  assert.ok(html.includes('↻ 8'));
});

test('Demo Role Switcher stays hidden when disabled and switches cleanly when enabled', async () => {
  // Disabled / 404 -> stays hidden
  const disabled = wowHarness();
  await disabled.api.loadDemoAccounts();
  assert.equal(disabled.get('#demo-auth-panel').hidden, true);
  assert.equal(disabled.get('#demo-role-switcher').hidden, true);

  // Enabled -> renders auth panel and topbar pills, switches session via POST /api/v1/demo/switch
  const calls = [];
  let switchedUser = null;
  const enabled = wowHarness({
    fetchImpl: async (url, options = {}) => {
      calls.push({ url, options });
      if (url === '/api/v1/demo/accounts') {
        return {
          ok: true,
          json: async () => ({
            enabled: true,
            workspace_name: 'Финансовый университет',
            accounts: [
              { email: 'student@fa.ru', role: 'employee', label: 'Студент', name: 'Иван Петров' },
              { email: 'operator@fa.ru', role: 'operator', label: 'Оператор', name: 'Анна Смирнова' }
            ]
          })
        };
      }
      if (url === '/api/v1/demo/switch') {
        return {
          ok: true,
          json: async () => ({ user: { id: 'op-2', email: 'operator@fa.ru', role: 'operator', display_name: 'Анна Смирнова' } })
        };
      }
      return { ok: false, status: 404, json: async () => ({}) };
    },
    support: {
      switchDemoSession: async user => { switchedUser = user; return true; }
    }
  });

  await enabled.api.loadDemoAccounts();
  assert.equal(enabled.get('#demo-auth-panel').hidden, false);
  assert.ok(enabled.get('#demo-auth-panel').innerHTML.includes('Быстрый вход в демо: Финансовый университет'));
  assert.equal(enabled.get('#demo-role-switcher').hidden, false);
  assert.ok(enabled.get('#demo-role-switcher').innerHTML.includes('demo-role-pill active'));

  const ok = await enabled.api.switchDemoAccount('operator@fa.ru', 'Оператор');
  assert.equal(ok, true);
  assert.equal(switchedUser.id, 'op-2');
  const switchCall = calls.find(c => c.url === '/api/v1/demo/switch');
  assert.ok(switchCall);
  assert.equal(switchCall.options.method, 'POST');
  assert.equal(switchCall.options.headers['X-FlowOps-Member'], undefined);
});

test('Pilot Scaling Calculator computes dynamic projections from measured analytics metrics', () => {
  const { api, get } = wowHarness();
  const report = {
    metrics: {
      deflection: { value: 40, unit: 'percent', kind: 'calculated', sample_size: 50 },
      active_hours: { value: 5, unit: 'hours', kind: 'measured', sample_size: 20 } // 15 min avg
    },
    economics: { baseline_minutes: 10 }
  };

  const metrics = api.computePilotMetrics(5000, report);
  assert.equal(metrics.autoTickets, 2000);
  assert.equal(metrics.handlingMinutes, 15);
  assert.equal(metrics.freedHours, 500);
  assert.equal(metrics.fte, 500 / 160);

  // Fallback to organization baseline minutes when measured active_hours is 0
  const fallback = api.computePilotMetrics(10000, {
    metrics: { deflection: { value: 30 }, active_hours: { value: 0, sample_size: 0 } },
    economics: { baseline_minutes: 12 }
  });
  assert.equal(fallback.autoTickets, 3000);
  assert.equal(fallback.handlingMinutes, 12);
  assert.equal(fallback.freedHours, 600);

  api.updatePilotCalculator(report);
  assert.ok(get('#pilot-roi-results').innerHTML.includes('Автоматически решено / мес'));
  assert.ok(get('#pilot-roi-results').innerHTML.includes('Эквивалент FTE'));

  // Two-way sync between numeric input, slider, and boundary clamping (500..20000)
  const input = get('#pilot-volume-input');
  const slider = get('#pilot-volume-slider');
  assert.equal(input.value, '5000');

  input.value = '10000';
  input.listeners.input.forEach(fn => fn());
  assert.equal(slider.value, '10000');
  assert.match(get('#pilot-roi-results').innerHTML, /4[\s\u00a0]?000/);

  input.value = '999999';
  input.listeners.change.forEach(fn => fn());
  assert.equal(slider.value, '20000');
  assert.equal(input.value, '20000');

  input.value = '10';
  input.listeners.blur.forEach(fn => fn());
  assert.equal(slider.value, '500');
  assert.equal(input.value, '500');
});

test('1C Ticket Context card renders only when configured and found, and escapes fields', () => {
  const { api } = wowHarness();
  assert.equal(api.renderOneCContextCard({ configured: false, found: false }), '');
  assert.equal(api.renderOneCContextCard({ configured: true, found: false }), '');

  const html = api.renderOneCContextCard({
    configured: true,
    found: true,
    employee: {
      full_name: 'Петров Иван <script>',
      department: 'ИТ-управление',
      position: 'Системный администратор',
      personnel_number: 'ТАБ-00412',
      campus: 'Ленинградский пр-т, 49'
    }
  });
  assert.ok(html.includes('Контекст из 1С (OData)'));
  assert.ok(html.includes('Петров Иван &lt;script&gt;'));
  assert.ok(!html.includes('<script>'));
  assert.ok(html.includes('ТАБ-00412'));
  assert.ok(html.includes('Ленинградский пр-т, 49'));
});

test('pilot volume numeric input and slider stay synchronized for custom whole values', () => {
 const {api,get}=wowHarness();
 api.updatePilotCalculator({metrics:{deflection:{value:40}}});
 const input=get('#pilot-volume-value'),slider=get('#pilot-volume-slider');
 input.validity={valid:true};input.value='12345';
 input.listeners.input[0]();
 assert.equal(slider.value,'12345');
 assert.equal(input.value,'12345');
 assert.match(get('#pilot-roi-results').innerHTML,/4[\s\u00a0\u202f]?938/);
 slider.value='6000';slider.listeners.input[0]();
 assert.equal(input.value,'6000');
 input.value='';input.validity.valid=false;input.listeners.input[0]();
 assert.equal(slider.value,'6000');
});
