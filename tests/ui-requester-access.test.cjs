const test = require('node:test');
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const { resolve } = require('node:path');
const { runInNewContext } = require('node:vm');

const indexHTML = readFileSync(resolve(__dirname, '../web/index.html'), 'utf8');
const platformJS = readFileSync(resolve(__dirname, '../web/platform.js'), 'utf8');
const operationsJS = readFileSync(resolve(__dirname, '../web/operations.js'), 'utf8');
const publicQRJS = readFileSync(resolve(__dirname, '../web/public-qr.js'), 'utf8');

function makeElement(id = '') {
  const listeners = {};
  const classes = new Set();
  return {
    id,
    value: '',
    textContent: '',
    innerHTML: '',
    href: '',
    hidden: false,
    disabled: false,
    required: false,
    checked: false,
    files: [],
    dataset: {},
    classList: {
      add: (c) => classes.add(c),
      remove: (c) => classes.delete(c),
      contains: (c) => classes.has(c),
    },
    addEventListener(type, fn) {
      listeners[type] = listeners[type] || [];
      listeners[type].push(fn);
    },
    async trigger(type, event = {}) {
      const ev = { preventDefault() {}, currentTarget: this, target: this, ...event };
      for (const fn of listeners[type] || []) {
        await fn(ev);
      }
    },
    focus() {},
    reset() { this.value = ''; },
    replaceChildren() { this.innerHTML = ''; },
    insertAdjacentHTML(_pos, html) { this.innerHTML += html; },
    querySelector() { return null; },
    querySelectorAll() { return []; },
  };
}

test('web/index.html contains requester access settings and public QR gate without inline scripts', () => {
  assert.match(indexHTML, /id="org-requester-access-section"/);
  assert.match(indexHTML, /id="org-requester-access-mode"/);
  assert.match(indexHTML, /value="invite_only"/);
  assert.match(indexHTML, /value="open_channels"/);
  assert.match(indexHTML, /value="email_domain_otp"/);
  assert.match(indexHTML, /id="org-requester-allowed-domains"/);
  assert.match(indexHTML, /id="org-requester-rate-5m"/);
  assert.match(indexHTML, /id="org-requester-rate-24h"/);
  assert.match(indexHTML, /id="public-qr-gate"/);
  assert.match(indexHTML, /id="public-qr-otp-request-form"/);
  assert.match(indexHTML, /id="public-qr-otp-verify-form"/);
  assert.match(indexHTML, /id="public-qr-ticket-form"/);
  assert.match(indexHTML, /id="public-qr-tracker"/);
  assert.match(indexHTML, /<script src="\/public-qr\.js\?v=1"><\/script>/);
  assert.doesNotMatch(indexHTML, /✨/);
});

test('web/platform.js manages requester_access mode, domains toggle, validation, and PUT payload', async () => {
  const bySelector = new Map();
  const reg = (sel, el = makeElement(sel)) => { bySelector.set(sel, el); return el; };

  const form = reg('#organization-form');
  const saveBtn = reg('#organization-save');
  const statusEl = reg('#organization-status');
  const modeEl = reg('#org-requester-access-mode');
  const hintEl = reg('#org-requester-access-hint');
  const domainsGroup = reg('#org-requester-domains-group');
  domainsGroup.hidden = true;
  const domainsInput = reg('#org-requester-allowed-domains');
  const rate5m = reg('#org-requester-rate-5m');
  const rate24h = reg('#org-requester-rate-24h');
  reg('#org-reasons');
  reg('#org-rates');
  reg('#org-reload');
  reg('#org-add-reason');
  reg('#org-add-rate');
  for (const name of [
    'org-name', 'org-description', 'org-industry', 'org-timezone', 'org-contact_email',
    'org-start', 'org-end', 'org-holidays', 'org-currency',
    'org-hourly_rate', 'org-baseline_minutes', 'org-monthly_infrastructure',
    'org-implementation', 'org-monthly_maintenance',
    'org-sla-clock', 'org-first_response_minutes', 'org-resolution_minutes',
  ]) {
    reg(`[name="${name}"]`);
  }

  let savedPayload = null;
  const loadedConfig = {
    revision: 3,
    name: 'Финансовый университет',
    description: 'Служба поддержки кампуса',
    industry: 'education',
    timezone: 'Europe/Moscow',
    contact_email: 'help@fa.ru',
    calendar: { days: [1, 2, 3, 4, 5], start: '09:00', end: '18:00', holidays: [] },
    economics: {
      currency: 'RUB', hourly_rate: 1200, baseline_minutes: 10,
      monthly_infrastructure: 0, implementation: 0, monthly_maintenance: 0,
      department_rates: {},
    },
    sla: { clock: 'business', first_response_minutes: 30, resolution_minutes: 240 },
    closure_reasons: [{ id: 'solved', label: 'Решено' }],
    requester_access: {
      mode: 'open_channels',
      allowed_domains: ['fa.ru'],
      rate_limit_5m: 12,
      rate_limit_24h: 50,
    },
  };

  const windowObj = {
    FlowOpsSupport: {
      generation: () => 1,
      identity: () => 'admin-1',
      organizationChanged: () => {},
      request: async (url, opts = {}) => {
        if (url === '/api/v1/settings/organization' && opts.method === 'PUT') {
          savedPayload = JSON.parse(opts.body);
          return { ...savedPayload, revision: 4 };
        }
        return structuredClone(loadedConfig);
      },
    },
  };
  const documentObj = {
    readyState: 'complete',
    querySelector: (s) => bySelector.get(s) || null,
    querySelectorAll: (s) => {
      if (s === '[name="org-working-day"]:checked') return [{ value: '1' }];
      if (s === '#org-reasons .org-pair') {
        return [{
          querySelector: (q) => q === '[data-key]' ? { value: 'solved' } : { value: 'Решено' },
        }];
      }
      return [];
    },
    addEventListener() {},
  };

  runInNewContext(platformJS, {
    window: windowObj,
    document: documentObj,
    structuredClone,
  });

  await windowObj.FlowOpsPlatform.openSettings();
  assert.equal(modeEl.value, 'open_channels');
  assert.equal(rate5m.value, 12);
  assert.equal(rate24h.value, 50);
  assert.equal(domainsGroup.hidden, true);
  assert.equal(domainsInput.required, false);
  assert.match(hintEl.textContent, /без регистрации/i);

  // Switching to email_domain_otp reveals and requires allowed domains.
  modeEl.value = 'email_domain_otp';
  await modeEl.trigger('change');
  assert.equal(domainsGroup.hidden, false);
  assert.equal(domainsInput.required, true);
  assert.equal(domainsInput.disabled, false);

  // Empty domains shows validation error before PUT.
  domainsInput.value = '   ';
  await form.trigger('submit');
  assert.equal(savedPayload, null);
  assert.match(statusEl.textContent, /домен/i);

  // Valid comma/newline/@ domains normalize and submit cleanly.
  domainsInput.value = '@FA.RU, edu.fa.ru\nfa.ru';
  rate5m.value = '8';
  rate24h.value = '30';
  await form.trigger('submit');
  assert.ok(savedPayload, 'expected PUT /api/v1/settings/organization');
  assert.deepEqual(savedPayload.requester_access, {
    mode: 'email_domain_otp',
    allowed_domains: ['fa.ru', 'edu.fa.ru'],
    rate_limit_5m: 8,
    rate_limit_24h: 30,
  });
  assert.equal(saveBtn.disabled, false);
});

test('web/operations.js renders Web QR, Telegram, and MAX deep links in asset preview', () => {
  const bySelector = new Map();
  const makeStub = () => makeElement();
  const documentObj = {
    readyState: 'loading',
    querySelector: (s) => bySelector.get(s) || makeStub(),
    querySelectorAll: () => [],
    addEventListener() {},
  };
  const windowObj = { FlowOpsSupport: null };
  runInNewContext(operationsJS, {
    window: windowObj,
    document: documentObj,
    Intl,
    Map,
    Set,
    URL,
    location: { href: 'http://localhost:8080/' },
    history: { replaceState() {} },
    structuredClone,
  });

  const html = windowObj.FlowOpsOperations.renderAssetPreview({
    id: 'd103abc',
    name: 'Компьютер в аудитории Д103',
    active: true,
    url: 'https://help.fa.ru/?asset=d103abc',
    telegram_url: 'https://t.me/fa_support_bot?start=asset_d103abc',
    max_url: 'https://max.ru/fa_support_bot?start=asset_d103abc',
  });
  assert.match(html, /https:\/\/help\.fa\.ru\/\?asset=d103abc/);
  assert.match(html, /https:\/\/t\.me\/fa_support_bot\?start=asset_d103abc/);
  assert.match(html, /https:\/\/max\.ru\/fa_support_bot\?start=asset_d103abc/);
  assert.match(html, /\/api\/v1\/assets\/d103abc\/qr/);
});

function createPublicQRHarness({ search = '', fetchImpl }) {
  const elements = new Map();
  const ids = [
    'auth-gate', 'public-qr-gate', 'public-qr-org', 'public-qr-title',
    'public-qr-status', 'public-qr-error', 'public-qr-to-login',
    'public-qr-asset-box', 'public-qr-asset-name', 'public-qr-asset-unit', 'public-qr-asset-desc',
    'public-qr-bot-links', 'public-qr-telegram-link', 'public-qr-max-link',
    'public-qr-otp-section', 'public-qr-otp-hint', 'public-qr-otp-request-form',
    'public-qr-otp-email', 'public-qr-otp-send', 'public-qr-otp-verify-form',
    'public-qr-otp-code', 'public-qr-otp-verify',
    'public-qr-ticket-form', 'public-qr-verified-badge', 'public-qr-message',
    'public-qr-contact', 'public-qr-attachment', 'public-qr-submit',
    'public-qr-result', 'public-qr-result-title', 'public-qr-result-meta',
    'public-qr-result-answer', 'public-qr-track-link-input', 'public-qr-copy-track', 'public-qr-open-track',
    'public-qr-tracker', 'public-qr-tracker-title', 'public-qr-tracker-meta',
    'public-qr-tracker-refresh', 'public-qr-tracker-asset', 'public-qr-tracker-reply',
    'public-qr-tracker-messages', 'public-qr-tracker-attachments',
  ];
  for (const id of ids) {
    const el = makeElement(id);
    if (id !== 'auth-gate') el.hidden = true;
    elements.set('#' + id, el);
  }
  const body = makeElement('body');
  body.classList.add('auth-required');

  const windowObj = {
    location: { href: 'http://localhost:8080/' + search, search },
    history: { replaceState() {} },
  };
  const documentObj = {
    readyState: 'complete',
    body,
    querySelector: (s) => elements.get(s) || null,
    addEventListener() {},
  };

  runInNewContext(publicQRJS, {
    window: windowObj,
    document: documentObj,
    fetch: fetchImpl,
    URL,
    URLSearchParams,
    navigator: { clipboard: { writeText: async () => {} } },
  });

  return { elements, windowObj, body };
}

test('web/public-qr.js preserves login gate in invite_only mode', async () => {
  const { elements } = createPublicQRHarness({
    search: '?asset=a1',
    fetchImpl: async () => ({
      ok: true,
      status: 200,
      text: async () => JSON.stringify({
        organization_name: 'Университет',
        requester_access_mode: 'invite_only',
        asset: { id: 'a1', name: 'Принтер 101' },
      }),
    }),
  });
  await new Promise((r) => setImmediate(r));
  assert.equal(elements.get('#public-qr-gate').hidden, true);
  assert.equal(elements.get('#auth-gate').hidden, false);
});

test('web/public-qr.js handles open_channels submission, >5MB file guard, and tracking link', async () => {
  let submittedBody = null;
  const { elements } = createPublicQRHarness({
    search: '?asset=d103',
    fetchImpl: async (url, opts = {}) => {
      if (url === '/api/v1/public/assets/d103') {
        return {
          ok: true,
          status: 200,
          text: async () => JSON.stringify({
            organization_name: 'Финансовый университет',
            requester_access_mode: 'open_channels',
            asset: { id: 'd103', name: 'Компьютер в аудитории Д103', unit_name: 'Аудитория Д103' },
            telegram_url: 'https://t.me/fa_bot?start=asset_d103',
          }),
        };
      }
      if (url === '/api/v1/public/assets/d103/tickets' && opts.method === 'POST') {
        submittedBody = JSON.parse(opts.body);
        return {
          ok: true,
          status: 201,
          text: async () => JSON.stringify({
            ticket_id: 88,
            status: 'assigned_to_operator',
            department: 'IT',
            tracking_token: 'trk_secret123',
            tracking_url: 'https://help.fa.ru/?track=trk_secret123',
          }),
        };
      }
      throw new Error('unexpected fetch: ' + url);
    },
  });
  await new Promise((r) => setImmediate(r));

  assert.equal(elements.get('#public-qr-gate').hidden, false);
  assert.equal(elements.get('#auth-gate').hidden, true);
  assert.equal(elements.get('#public-qr-asset-name').textContent, 'Компьютер в аудитории Д103');
  assert.equal(elements.get('#public-qr-otp-section').hidden, true);
  assert.equal(elements.get('#public-qr-ticket-form').hidden, false);

  // Oversized file > 5MB is rejected client-side.
  elements.get('#public-qr-message').value = 'Не включается экран';
  elements.get('#public-qr-attachment').files = [{ size: 6 * 1024 * 1024, type: 'image/png', name: 'huge.png' }];
  await elements.get('#public-qr-ticket-form').trigger('submit');
  assert.equal(submittedBody, null);
  assert.match(elements.get('#public-qr-error').textContent, /5 МБ/);

  // Clear oversized file and submit cleanly.
  elements.get('#public-qr-attachment').files = [];
  elements.get('#public-qr-contact').value = 'Анна, ПИ22-1';
  await elements.get('#public-qr-ticket-form').trigger('submit');
  assert.deepEqual(submittedBody, { message: 'Не включается экран', contact_name: 'Анна, ПИ22-1' });
  assert.equal(elements.get('#public-qr-result').hidden, false);
  assert.equal(elements.get('#public-qr-track-link-input').value, 'https://help.fa.ru/?track=trk_secret123');
});

test('web/public-qr.js completes email_domain_otp step before submitting ticket', async () => {
  const calls = [];
  const { elements } = createPublicQRHarness({
    search: '?asset=d103',
    fetchImpl: async (url, opts = {}) => {
      calls.push({ url, method: opts.method || 'GET', body: opts.body });
      if (url === '/api/v1/public/assets/d103') {
        return {
          ok: true,
          status: 200,
          text: async () => JSON.stringify({
            organization_name: 'Финансовый университет',
            requester_access_mode: 'email_domain_otp',
            allowed_domains: ['fa.ru', 'edu.fa.ru'],
            asset: { id: 'd103', name: 'Компьютер в аудитории Д103' },
          }),
        };
      }
      if (url === '/api/v1/public/assets/d103/otp/request') {
        return { ok: true, status: 200, text: async () => JSON.stringify({ status: 'sent', email: 'student@fa.ru' }) };
      }
      if (url === '/api/v1/public/assets/d103/otp/verify') {
        return { ok: true, status: 200, text: async () => JSON.stringify({ verified: true, email: 'student@fa.ru', verification_token: 'qrv_tok999' }) };
      }
      if (url === '/api/v1/public/assets/d103/tickets') {
        return { ok: true, status: 201, text: async () => JSON.stringify({ ticket_id: 91, status: 'new', department: 'IT', tracking_token: 'trk_91', tracking_url: '/?track=trk_91' }) };
      }
      throw new Error('unexpected fetch: ' + url);
    },
  });
  await new Promise((r) => setImmediate(r));

  assert.equal(elements.get('#public-qr-otp-section').hidden, false);
  assert.equal(elements.get('#public-qr-ticket-form').hidden, true);
  assert.match(elements.get('#public-qr-otp-hint').textContent, /fa\.ru/);

  // Step 1: Request OTP.
  elements.get('#public-qr-otp-email').value = 'student@fa.ru';
  await elements.get('#public-qr-otp-request-form').trigger('submit');
  assert.equal(elements.get('#public-qr-otp-verify-form').hidden, false);

  // Step 2: Verify 6-digit code.
  elements.get('#public-qr-otp-code').value = '123456';
  await elements.get('#public-qr-otp-verify-form').trigger('submit');
  assert.equal(elements.get('#public-qr-otp-section').hidden, true);
  assert.equal(elements.get('#public-qr-ticket-form').hidden, false);
  assert.match(elements.get('#public-qr-verified-badge').textContent, /student@fa\.ru/);

  // Step 3: Submit ticket with verification_token.
  elements.get('#public-qr-message').value = 'Не работает мышь';
  await elements.get('#public-qr-ticket-form').trigger('submit');
  const submitCall = calls.find((c) => c.url.endsWith('/tickets'));
  assert.equal(JSON.parse(submitCall.body).verification_token, 'qrv_tok999');
});

test('web/public-qr.js shows suspended notice and loads single-ticket tracker', async () => {
  const suspended = createPublicQRHarness({
    search: '?asset=d103',
    fetchImpl: async () => ({
      ok: false,
      status: 403,
      text: async () => JSON.stringify({ code: 'workspace_suspended', error: 'Организация временно приостановлена.' }),
    }),
  });
  await new Promise((r) => setImmediate(r));
  assert.equal(suspended.elements.get('#public-qr-gate').hidden, false);
  assert.equal(suspended.elements.get('#public-qr-ticket-form').hidden, true);
  assert.match(suspended.elements.get('#public-qr-error').textContent, /приостановлена/);

  const tracker = createPublicQRHarness({
    search: '?track=trk_abc',
    fetchImpl: async (url) => {
      assert.equal(url, '/api/v1/public/tickets/trk_abc');
      return {
        ok: true,
        status: 200,
        text: async () => JSON.stringify({
          ticket_id: 88,
          organization_name: 'Финансовый университет',
          subject: 'Не включается проектор',
          status: 'in_progress',
          department: 'IT',
          asset: { name: 'Проектор Д103' },
          messages: [{ id: 1, role: 'operator', body: 'Мастер уже идёт в аудиторию.' }],
          attachments: [{ id: 'f1', filename: 'photo.jpg', mime: 'image/jpeg', size: 12000 }],
        }),
      };
    },
  });
  await new Promise((r) => setImmediate(r));
  assert.equal(tracker.elements.get('#public-qr-tracker').hidden, false);
  assert.match(tracker.elements.get('#public-qr-tracker-title').textContent, /Не включается проектор/);
  assert.match(tracker.elements.get('#public-qr-tracker-messages').innerHTML, /Мастер уже идёт/);
  assert.match(tracker.elements.get('#public-qr-tracker-attachments').textContent, /photo\.jpg/);
});
