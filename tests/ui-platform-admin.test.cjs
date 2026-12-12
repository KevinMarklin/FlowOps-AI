const test = require('node:test');
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const { resolve } = require('node:path');
const { runInNewContext } = require('node:vm');

const platformAdminJS = readFileSync(resolve(__dirname, '../internal/platformadmin/ui/platform-admin.js'), 'utf8');
const platformAdminCSS = readFileSync(resolve(__dirname, '../internal/platformadmin/ui/platform-admin.css'), 'utf8');
const platformAdminHTML = readFileSync(resolve(__dirname, '../internal/platformadmin/ui/index.html'), 'utf8');
const appSource = readFileSync(resolve(__dirname, '../web/app.js'), 'utf8');
const wowSource = readFileSync(resolve(__dirname, '../web/wow.js'), 'utf8');
const mainIndexHTML = readFileSync(resolve(__dirname, '../web/index.html'), 'utf8');

function extractAppFn(name) {
  const start = appSource.search(new RegExp(`^  (?:async )?function ${name}\\(`, 'm'));
  assert.ok(start >= 0, `function ${name} not found in web/app.js`);
  const rest = appSource.slice(start);
  const end = rest.slice(1).search(/\n  (?:async )?function /);
  return end < 0 ? rest : rest.slice(0, end + 1);
}

function makeElement(id = '') {
  const attrs = new Map();
  const classes = new Set();
  const listeners = {};
  return {
    id,
    value: '',
    textContent: '',
    innerHTML: '',
    hidden: false,
    disabled: false,
    required: false,
    open: false,
    focused: false,
    returnValue: '',
    dataset: {},
    classList: {
      add: c => classes.add(c),
      remove: c => classes.delete(c),
      contains: c => classes.has(c),
      toggle: (c, force) => {
        const next = force !== undefined ? Boolean(force) : !classes.has(c);
        if (next) classes.add(c);
        else classes.delete(c);
        return next;
      }
    },
    setAttribute(k, v) { attrs.set(k, String(v)); },
    getAttribute(k) { return attrs.get(k); },
    removeAttribute(k) { attrs.delete(k); if (k === 'value') this.value = ''; },
    hasAttribute(k) { return attrs.has(k); },
    addEventListener(type, fn) { (listeners[type] ||= []).push(fn); },
    dispatch(type, extra = {}) {
      for (const fn of (listeners[type] || [])) {
        fn({ preventDefault() {}, currentTarget: this, target: this, ...extra });
      }
    },
    focus() { this.focused = true; },
    showModal() { this.open = true; },
    close() {
      const wasOpen = this.open;
      this.open = false;
      if (wasOpen) this.dispatch('close');
    },
    querySelector() { return null; },
    querySelectorAll() { return []; }
  };
}

function platformAdminHarness({ fetchImpl, cookie = '' } = {}) {
  const nodes = new Map();
  const get = selector => {
    if (!nodes.has(selector)) nodes.set(selector, makeElement(selector));
    return nodes.get(selector);
  };

  // Pre-seed tab buttons so switchTab updates active/aria-current cleanly.
  const tabButtons = ['workspaces', 'keys', 'monitoring'].map(name => {
    const btn = makeElement(`tab-${name}`);
    btn.dataset.saTab = name;
    return btn;
  });

  // Pre-seed sensible defaults for key creation form.
  get('#sa-key-org-type').value = 'education';
  get('#sa-key-pilot-stage').value = 'shadow';
  get('#sa-key-ai-limit').value = '250';
  get('#sa-key-budget').value = '60000';
  get('#sa-key-expires-hours').value = '72';

  const docListeners = {};
  const winListeners = {};
  const storage = new Map();
  let clipboardText = '';

  const context = {
    window: {
      innerWidth: 1280,
      addEventListener(type, fn) { (winListeners[type] ||= []).push(fn); }
    },
    document: {
      readyState: 'complete',
      cookie,
      documentElement: { dataset: { theme: 'light' } },
      body: makeElement('body'),
      querySelector: get,
      querySelectorAll(selector) {
        if (selector === '.sa-tab') return tabButtons;
        return [];
      },
      addEventListener(type, fn) { (docListeners[type] ||= []).push(fn); }
    },
    navigator: {
      clipboard: {
        writeText: async text => { clipboardText = text; }
      }
    },
    localStorage: {
      getItem: k => (storage.has(k) ? storage.get(k) : null),
      setItem: (k, v) => storage.set(k, String(v))
    },
    fetch: fetchImpl || (async () => ({ ok: false, status: 401, json: async () => ({ error: 'Unauthorized' }) })),
    Intl,
    Date,
    Number,
    URL,
    encodeURIComponent,
    decodeURIComponent
  };
  context.window.document = context.document;
  runInNewContext(platformAdminJS, context);
  return {
    api: context.window.FlowOpsPlatformAdmin,
    get,
    tabButtons,
    context,
    getClipboard: () => clipboardText
  };
}

test('SuperAdmin UI: login validates 6-digit TOTP, sends CSRF on mutations, and renders workspaces with 30d tickets', async () => {
  const calls = [];
  const h = platformAdminHarness({
    fetchImpl: async (url, opts = {}) => {
      calls.push({ url, method: opts.method || 'GET', headers: opts.headers || {}, body: opts.body ? JSON.parse(opts.body) : null });
      if (url === '/platform-admin/api/me') {
        return { ok: false, status: 401, json: async () => ({ error: 'unauthorized' }) };
      }
      if (url === '/platform-admin/api/login') {
        if (JSON.parse(opts.body).totp_code === '111111') {
          return { ok: false, status: 429, json: async () => ({ error: 'Слишком много попыток входа. Повторите через минуту' }) };
        }
        return {
          ok: true,
          status: 200,
          json: async () => ({
            admin: { id: 'pa_1', email: 'root@platform.ru', totp_enabled: true, is_active: true },
            csrf_token: 'csrf-from-login-123'
          })
        };
      }
      if (url === '/platform-admin/api/workspaces' && (opts.method || 'GET') === 'GET') {
        return {
          ok: true,
          status: 200,
          json: async () => ({
            workspaces: [{
              tenant_id: 'ws_vuz_1',
              name: 'Университет Альфа',
              organization_type: 'education',
              status: 'pilot',
              pilot_stage: 'shadow',
              daily_ai_limit: 200,
              monthly_budget_rub: 50000,
              tickets_total: 120,
              tickets_last_30d: 34,
              active_users: 15,
              ai_calls_today: 41
            }]
          })
        };
      }
      if (url === '/platform-admin/api/workspaces/ws_vuz_1' && opts.method === 'PATCH') {
        return {
          ok: true,
          status: 200,
          json: async () => ({
            workspace: {
              tenant_id: 'ws_vuz_1',
              name: 'Университет Альфа',
              organization_type: 'education',
              status: 'suspended',
              pilot_stage: 'paused',
              daily_ai_limit: 50,
              monthly_budget_rub: 0,
              tickets_total: 120,
              tickets_last_30d: 34,
              active_users: 15,
              ai_calls_today: 41
            }
          })
        };
      }
      return { ok: true, status: 200, json: async () => ({}) };
    }
  });

  // Invalid non-6-digit TOTP must fail client-side without calling /login.
  h.get('#sa-email').value = 'root@platform.ru';
  h.get('#sa-password').value = 'StrongPass!2026';
  h.get('#sa-totp').value = '123';
  const beforeCalls = calls.length;
  await h.api.submitLogin({ preventDefault() {} });
  assert.equal(calls.length, beforeCalls);
  assert.equal(h.get('#sa-totp').getAttribute('aria-invalid'), 'true');
  assert.match(h.get('#sa-login-error').textContent, /6-значный/);

  // 429 rate-limit error is clearly displayed.
  h.get('#sa-totp').value = '111111';
  await h.api.submitLogin({ preventDefault() {} });
  assert.match(h.get('#sa-login-error').textContent, /Слишком много попыток/);

  // Valid login succeeds, loads workspaces table with 30-day tickets & AI quota.
  h.get('#sa-totp').value = '654321';
  await h.api.submitLogin({ preventDefault() {} });
  await new Promise(r => setImmediate(r));
  assert.equal(h.get('#sa-login-gate').hidden, true);
  assert.equal(h.get('#sa-admin-email').textContent, 'root@platform.ru');
  assert.ok(h.get('#sa-workspaces-body').innerHTML.includes('ws_vuz_1'));
  assert.ok(h.get('#sa-workspaces-body').innerHTML.includes('34'));
  assert.ok(h.get('#sa-workspaces-body').innerHTML.includes('41 / 200'));

  // Edit drawer PATCH sends X-Platform-CSRF-Token header.
  h.api.openWorkspaceDrawer('ws_vuz_1');
  h.get('#sa-edit-status').value = 'suspended';
  h.get('#sa-edit-pilot-stage').value = 'paused';
  h.get('#sa-edit-ai-limit').value = '50';
  h.get('#sa-edit-budget').value = '0';
  await h.api.saveWorkspace({ preventDefault() {} });

  const patchCall = calls.find(c => c.method === 'PATCH' && c.url === '/platform-admin/api/workspaces/ws_vuz_1');
  assert.ok(patchCall, 'expected PATCH /platform-admin/api/workspaces/ws_vuz_1');
  assert.equal(patchCall.headers['X-Platform-CSRF-Token'], 'csrf-from-login-123');
  assert.equal(patchCall.body.status, 'suspended');
  assert.equal(patchCall.body.daily_ai_limit, 50);
});

test('SuperAdmin UI: one-time provisioning key is wiped from DOM and JS memory on modal close, tab switch, and logout', async () => {
  const calls = [];
  const h = platformAdminHarness({
    cookie: 'flowops_platform_csrf=cookie-csrf-999',
    fetchImpl: async (url, opts = {}) => {
      calls.push({ url, method: opts.method || 'GET', headers: opts.headers || {} });
      if (url === '/platform-admin/api/me') {
        return { ok: true, status: 200, json: async () => ({ admin: { id: 'pa_1', email: 'root@platform.ru' } }) };
      }
      if (url === '/platform-admin/api/provisioning-keys' && opts.method === 'POST') {
        return {
          ok: true,
          status: 201,
          json: async () => ({
            key: {
              id: 'pk_abc',
              key_prefix: 'flwp_SECRET1',
              org_name_hint: 'МГТУ Тест',
              organization_type: 'education',
              pilot_stage: 'shadow',
              daily_ai_limit: 250,
              monthly_budget_rub: 60000,
              expires_at: new Date(Date.now() + 72 * 3600 * 1000).toISOString()
            },
            raw_key: 'flwp_SECRET1234567890_ONE_TIME_ONLY'
          })
        };
      }
      if (url === '/platform-admin/api/provisioning-keys/pk_abc' && opts.method === 'DELETE') {
        return {
          ok: true,
          status: 200,
          json: async () => ({
            key: {
              id: 'pk_abc',
              key_prefix: 'flwp_SECRET1',
              org_name_hint: 'МГТУ Тест',
              organization_type: 'education',
              pilot_stage: 'shadow',
              daily_ai_limit: 250,
              monthly_budget_rub: 60000,
              expires_at: new Date(Date.now() + 72 * 3600 * 1000).toISOString(),
              revoked_at: new Date().toISOString()
            }
          })
        };
      }
      if (url === '/platform-admin/api/provisioning-keys') {
        return { ok: true, status: 200, json: async () => ({ keys: [] }) };
      }
      if (url === '/platform-admin/api/workspaces') {
        return { ok: true, status: 200, json: async () => ({ workspaces: [] }) };
      }
      if (url === '/platform-admin/api/logout') {
        return { ok: true, status: 200, json: async () => ({ ok: true }) };
      }
      return { ok: true, status: 200, json: async () => ({}) };
    }
  });
  await new Promise(r => setImmediate(r));

  h.api.switchTab('keys');
  h.get('#sa-key-org-hint').value = 'МГТУ Тест';
  await h.api.createProvisioningKey({ preventDefault() {} });

  // Raw key is shown once in dialog and can be copied.
  assert.equal(h.api.hasRevealedKey(), true);
  assert.equal(h.get('#sa-revealed-key').value, 'flwp_SECRET1234567890_ONE_TIME_ONLY');
  assert.equal(h.get('#sa-key-dialog').open, true);
  await h.api.copyRevealedKey();
  assert.equal(h.getClipboard(), 'flwp_SECRET1234567890_ONE_TIME_ONLY');

  // Closing the modal wipes raw_key from both DOM and closure memory.
  h.get('#sa-key-dialog').close();
  assert.equal(h.api.hasRevealedKey(), false);
  assert.equal(h.get('#sa-revealed-key').value, '');
  assert.equal(h.get('#sa-revealed-key-meta').textContent, '');

  // Switching tabs ALSO wipes an open revealed key.
  h.api.showRevealedKey({ org_name_hint: 'Test', expires_at: new Date().toISOString() }, 'flwp_SECOND_SECRET');
  assert.equal(h.api.hasRevealedKey(), true);
  h.api.switchTab('workspaces');
  assert.equal(h.api.hasRevealedKey(), false);
  assert.equal(h.get('#sa-revealed-key').value, '');

  // Revoking key sends DELETE with X-Platform-CSRF-Token cookie value.
  await h.api.revokeProvisioningKey('pk_abc', makeElement('btn'));
  const delCall = calls.find(c => c.method === 'DELETE' && c.url === '/platform-admin/api/provisioning-keys/pk_abc');
  assert.ok(delCall);
  assert.equal(delCall.headers['X-Platform-CSRF-Token'], 'cookie-csrf-999');
  assert.ok(h.get('#sa-keys-body').innerHTML.includes('Отозван'));

  // Logging out wipes revealed key and sends CSRF header on POST /logout.
  h.api.showRevealedKey({ org_name_hint: 'Test', expires_at: new Date().toISOString() }, 'flwp_THIRD_SECRET');
  await h.api.logout();
  assert.equal(h.api.hasRevealedKey(), false);
  assert.equal(h.get('#sa-revealed-key').value, '');
  const logoutCall = calls.find(c => c.method === 'POST' && c.url === '/platform-admin/api/logout');
  assert.ok(logoutCall);
  assert.equal(logoutCall.headers['X-Platform-CSRF-Token'], 'cookie-csrf-999');
});

test('SuperAdmin UI: monitoring renders DB/AI/deliveries health and escapes XSS in audit logs', async () => {
  const h = platformAdminHarness({
    fetchImpl: async url => {
      if (url === '/platform-admin/api/me') {
        return { ok: true, status: 200, json: async () => ({ admin: { id: 'pa_1', email: 'root@platform.ru' } }) };
      }
      if (url === '/platform-admin/api/health') {
        return {
          ok: true,
          status: 200,
          json: async () => ({
            status: 'ok',
            database: { status: 'ok', latency_ms: 4 },
            ai_provider: { mode: 'llm', provider: 'Yandex AI Studio (РФ контур)', model: 'aliceai-llm', configured: true },
            ticket_deliveries: { pending: 3, processing: 1, failed: 2, sent_last_24h: 45 }
          })
        };
      }
      if (url.startsWith('/platform-admin/api/audit')) {
        return {
          ok: true,
          status: 200,
          json: async () => ({
            entries: [{
              id: 1,
              created_at: '2026-12-12T05:00:00Z',
              event_type: 'WORKSPACE_UPDATED',
              admin_email: 'root@platform.ru',
              target_type: 'workspace',
              target_id: 'ws_1',
              ip: '10.100.0.5',
              details: { note: '<script>alert(1)</script>' }
            }]
          })
        };
      }
      return { ok: true, status: 200, json: async () => ({ workspaces: [] }) };
    }
  });
  await new Promise(r => setImmediate(r));
  await h.api.loadMonitoring();

  assert.equal(h.get('#sa-health-db-detail').textContent, '4 мс');
  assert.equal(h.get('#sa-health-ai-detail').textContent, 'Yandex AI Studio (РФ контур)');
  assert.equal(h.get('#sa-health-pending').textContent, '3');
  assert.equal(h.get('#sa-health-failed').textContent, '2');
  const auditHTML = h.get('#sa-audit-body').innerHTML;
  assert.ok(!auditHTML.includes('<script>alert(1)</script>'));
  assert.ok(auditHTML.includes('&lt;script&gt;alert(1)&lt;/script&gt;'));
});

test('Main workspace registration enforces provisioning_key when open_workspace_signup=false and keeps demo open when true', async () => {
  // 1. Verify wow.js forwards open_workspace_signup from /api/v1/demo/accounts even when demo enabled=false.
  let appliedPolicy = null;
  const wowCtx = {
    window: {
      FlowOpsSupport: {
        currentUser: () => null,
        applyWorkspaceSignupPolicy(v) { appliedPolicy = v; }
      }
    },
    document: {
      querySelector: () => null,
      querySelectorAll: () => []
    },
    fetch: async () => ({
      ok: true,
      status: 200,
      json: async () => ({ enabled: false, accounts: [], open_workspace_signup: false })
    }),
    Intl,
    Math
  };
  runInNewContext(wowSource, wowCtx);
  await wowCtx.window.FlowOpsWow.loadDemoAccounts();
  assert.equal(appliedPolicy, false);

  // 2. Test applyWorkspaceSignupPolicy + createWorkspace from web/app.js.
  const nodes = {
    '#workspace-name': makeElement('#workspace-name'),
    '#workspace-type': makeElement('#workspace-type'),
    '#workspace-provisioning-key-group': makeElement('#workspace-provisioning-key-group'),
    '#workspace-provisioning-key': makeElement('#workspace-provisioning-key'),
    '#workspace-template-note': makeElement('#workspace-template-note'),
    '#workspace-result': makeElement('#workspace-result'),
    '#workspace-submit': makeElement('#workspace-submit'),
    '#operator-token': makeElement('#operator-token'),
    '#activation-details': makeElement('#activation-details'),
    '#activation-summary': makeElement('#activation-summary'),
    '#activation-email': makeElement('#activation-email'),
    '#auth-error': makeElement('#auth-error')
  };
  nodes['#workspace-name'].value = 'Новый Университет';
  nodes['#workspace-type'].value = 'education';

  let fetchCalls = [];
  let nextResponse = { ok: false, status: 403, json: async () => ({ error: 'Срок действия ключа активации истёк' }) };
  const appCtx = {
    openWorkspaceSignup: true,
    $: s => nodes[s] || null,
    on() {},
    toast() {},
    escapeHTML: s => String(s),
    fetch: async (url, opts) => {
      fetchCalls.push({ url, body: JSON.parse(opts.body) });
      return nextResponse;
    }
  };
  runInNewContext(
    `${extractAppFn('applyWorkspaceSignupPolicy')}\n${extractAppFn('workspaceSignupErrorMessage')}\n${extractAppFn('createWorkspace')}\nthis.applyPolicy=applyWorkspaceSignupPolicy;this.create=createWorkspace;`,
    appCtx
  );

  // When open_workspace_signup=false: key group shown and required; empty key blocked client-side.
  appCtx.applyPolicy(false);
  assert.equal(nodes['#workspace-provisioning-key-group'].hidden, false);
  assert.equal(nodes['#workspace-provisioning-key'].required, true);

  await appCtx.create({ preventDefault() {} });
  assert.equal(fetchCalls.length, 0);
  assert.equal(nodes['#workspace-provisioning-key'].getAttribute('aria-invalid'), 'true');
  assert.match(nodes['#workspace-result'].textContent, /Введите одноразовый ключ/);

  // Expired key (403) shows server error clearly.
  nodes['#workspace-provisioning-key'].value = 'flwp_expired';
  await appCtx.create({ preventDefault() {} });
  assert.equal(fetchCalls.length, 1);
  assert.equal(fetchCalls[0].body.provisioning_key, 'flwp_expired');
  assert.match(nodes['#workspace-result'].textContent, /Срок действия ключа активации истёк/);
  assert.equal(nodes['#workspace-provisioning-key'].getAttribute('aria-invalid'), 'true');

  // Already used key (409) shows clear error.
  nextResponse = { ok: false, status: 409, json: async () => ({ error: 'Этот ключ активации уже использован' }) };
  nodes['#workspace-provisioning-key'].value = 'flwp_used';
  await appCtx.create({ preventDefault() {} });
  assert.match(nodes['#workspace-result'].textContent, /уже использован/);

  // Valid key (201) succeeds and clears provisioning key input from DOM.
  nextResponse = {
    ok: true,
    status: 201,
    json: async () => ({ tenant_id: 'ws_new', token: 'op_owner_123', starter_documents: 4 })
  };
  nodes['#workspace-provisioning-key'].value = 'flwp_valid_once';
  await appCtx.create({ preventDefault() {} });
  assert.equal(nodes['#workspace-provisioning-key'].value, '');
  assert.equal(nodes['#operator-token'].value, 'op_owner_123');
  assert.equal(nodes['#activation-details'].open, true);

  // When open_workspace_signup=true (demo mode): key group hidden and not required.
  appCtx.applyPolicy(true);
  assert.equal(nodes['#workspace-provisioning-key-group'].hidden, true);
  assert.equal(nodes['#workspace-provisioning-key'].required, false);
  fetchCalls = [];
  await appCtx.create({ preventDefault() {} });
  assert.equal(fetchCalls.length, 1);
  assert.equal(fetchCalls[0].body.provisioning_key, undefined);
});

test('SuperAdmin UI follows DESIGN.md tokens, responsive rules, and no gradients or sparkles', () => {
  assert.ok(platformAdminCSS.includes("font-family: 'Golos Text'"));
  assert.ok(platformAdminCSS.includes('--ink: #172f43'));
  assert.ok(platformAdminCSS.includes('--blue-dark: #075b65'));
  assert.ok(platformAdminCSS.includes('--bg: #f2f5f7'));
  assert.ok(platformAdminCSS.includes('--card: #ffffff'));
  assert.ok(platformAdminCSS.includes('html[data-theme="dark"]'));
  assert.ok(platformAdminCSS.includes('@media (max-width: 900px)'));
  assert.ok(platformAdminCSS.includes('@media (max-width: 600px)'));
  assert.ok(!/gradient\(/i.test(platformAdminCSS), 'DESIGN.md forbids decorative gradients');
  assert.ok(!platformAdminHTML.includes('✨') && !platformAdminJS.includes('✨'), 'DESIGN.md forbids sparkle symbols');
  assert.ok(mainIndexHTML.includes('id="workspace-provisioning-key-group"'));
});
