const { readFileSync } = require('node:fs');
const { resolve } = require('node:path');
const { runInNewContext } = require('node:vm');
const test = require('node:test');
const assert = require('node:assert/strict');
const source = readFileSync(resolve(__dirname, '../web/app.js'), 'utf8');
function fn(name) {
  const start = source.search(new RegExp(`^  (?:async )?function ${name}\\(`, 'm'));
  assert.ok(start >= 0);
  const rest = source.slice(start), end = rest.slice(1).search(/\n  (?:async )?function /);
  return end < 0 ? rest : rest.slice(0, end + 1);
}
function harness(extra = {}) {
  const input = { value: '' }, link = { hidden: true, removeAttribute() { delete this.href; } };
  const expiry = {}, box = { hidden: true }, button = { disabled: false };
  const dialog = { open: true }, error = { hidden: true }, row = { dataset: { personalChannel: 'telegram' } };
  const context = {
    settingsEpoch: 1, URL, Date, hasSession: () => true,
    loadPersonalLinks() {},
    $: (selector) => ({ '#user-settings': dialog, '#user-settings-error': error, '[data-personal-code]': box, input, '[data-open-bot]': link, '[data-code-expiry]': expiry }[selector]),
    $$: () => [button], ...extra,
  };
  return { context, row, input, link, box, dialog, run(name) { runInNewContext(`${fn(name)}\nthis.invoke=${name}`, context); return context.invoke; } };
}
test('closed and reopened settings ignore an older status response', async () => {
  let complete;
  const h = harness({ api: () => new Promise(resolve => { complete = resolve; }), $$: () => { throw new Error('stale response touched controls'); } });
  const task = h.run('loadPersonalLinks')();
  h.context.settingsEpoch++;
  complete({ can_connect: true, channels: {} });
  await task;
});
test('connection action is not submitted twice while its request is pending', async () => {
  let complete, calls = 0;
  const h = harness({ api: () => { calls++; return new Promise(resolve => { complete = resolve; }); } });
  const change = h.run('changePersonalLink');
  const pending = change(h.row, false);
  await change(h.row, false);
  assert.equal(calls, 1);
  complete({ command: '/link synthetic', expires_at: new Date().toISOString(), open_url: 'https://t.me/FlowOps_bot?start=synthetic' });
  await pending;
  assert.equal(h.link.hidden, false);
  assert.equal(h.row.dataset.busy, undefined);
});
test('unsafe bot URLs are rejected and late-issued codes stay hidden', async () => {
  const h = harness({ api: async () => ({ command: '/link synthetic', expires_at: new Date().toISOString(), open_url: 'https://attacker.example/?start=synthetic' }) });
  await h.run('changePersonalLink')(h.row, false);
  assert.equal(h.link.hidden, true);
  assert.equal(h.link.href, undefined);
  let complete;
  const late = harness({ api: () => new Promise(resolve => { complete = resolve; }) });
  const task = late.run('changePersonalLink')(late.row, false);
  late.context.settingsEpoch++;
  complete({ command: '/link must-not-display', expires_at: new Date().toISOString() });
  await task;
  assert.equal(late.input.value, '');
  assert.equal(late.box.hidden, true);
});

test('work heartbeat does not reset the operator inactivity clock', async () => {
  const context = { state: { user: { role: 'operator' } }, sessionGeneration: 1,
    workState: { id: '42', running: true, busy: false, activity: 123, seconds: 0 },
    hasSession: () => true, api: async () => ({ active_seconds: 15, running: true }), renderWork() {}, toast() {}, Date };
  runInNewContext(`${fn('trackWork')}\nthis.track = trackWork;`, context);
  assert.equal(await context.track('42', 'heartbeat'), true);
  assert.equal(context.workState.activity, 123);
});

test('late work response cannot replace another account work state', async () => {
  let complete;
  const context = { state: { user: { role: 'operator' } }, sessionGeneration: 1,
    workState: { id: '42', running: true, busy: false, activity: 123, seconds: 0 },
    hasSession: () => true, api: () => new Promise(resolve => { complete = resolve; }), renderWork() {}, toast() {}, Date };
  runInNewContext(`${fn('trackWork')}\nthis.track = trackWork;`, context);
  const pending = context.track('42', 'start');
  context.sessionGeneration++;
  context.workState = { id: null, running: false, busy: false, activity: 0, seconds: 0 };
  complete({ active_seconds: 999, running: true });
  assert.equal(await pending, false);
  assert.equal(context.workState.id, null);
  assert.equal(context.workState.seconds, 0);
});

function channelHarness(apiImpl) {
  const makeClassList = () => {
    const set = new Set();
    return {
      add: c => set.add(c),
      remove: c => set.delete(c),
      contains: c => set.has(c),
      toggle: (c, f) => { const next = f ?? !set.has(c); if (next) set.add(c); else set.delete(c); return next; }
    };
  };
  const makeCard = name => ({
    dataset: { channelCard: name, configured: 'false', savedHosts: '', savedUser: '' },
    owner: { textContent: '' },
    status: { textContent: 'Не проверен', classList: makeClassList() },
    disable: { hidden: true }
  });
  const cards = { telegram: makeCard('telegram'), max: makeCard('max'), email: makeCard('email') };
  const inputs = {
    '#builder-telegram-token': { value: '' },
    '#builder-max-token': { value: '' },
    '#builder-mail-hosts': { value: '' },
    '#builder-mail-user': { value: '' },
    '#builder-mail-password': { value: '', placeholder: '' }
  };
  const toasts = [];
  let refreshed = 0;
  const context = {
    builderDirty: { style: false, channels: false },
    builderDepartments: [],
    applyDepartments() {},
    renderBuilderDepartments() {},
    renderChannels() {},
    refreshConnectedChannels() { refreshed++; },
    toast: msg => toasts.push(msg),
    api: apiImpl,
    $: (sel, scope) => {
      if (sel in inputs) return inputs[sel];
      if (scope === undefined) {
        const m = sel.match(/^\[data-channel-card="([^"]+)"\]$/);
        if (m) return cards[m[1]] || null;
        return null;
      }
      if (sel === '.channel-status') return scope.status;
      if (sel === '[data-disable-channel]') return scope.disable;
      if (sel.startsWith('[data-channel-owner=')) return scope.owner;
      return null;
    },
    $$: sel => sel === '[data-channel-card]' ? [cards.telegram, cards.max, cards.email] : []
  };
  const code = [
    fn('loadBuilderSettings'),
    fn('channelConfigPayload'),
    fn('setChannelCardStatus'),
    fn('clearChannelInputs'),
    fn('saveBuilderChannel'),
    fn('disableBuilderChannel'),
    fn('checkBuilderChannel')
  ].join('\n');
  runInNewContext(`${code}\nthis.fns = { loadBuilderSettings, channelConfigPayload, saveBuilderChannel, disableBuilderChannel, checkBuilderChannel };`, context);
  return { context, cards, inputs, toasts, refreshed: () => refreshed, fns: context.fns };
}

test('Telegram and MAX check/save/disable update Russian statuses and surface Russian errors', async () => {
  const calls = [];
  const h = channelHarness(async (path, opts = {}) => {
    calls.push({ path, method: opts.method || 'GET', body: opts.body ? JSON.parse(opts.body) : null });
    if (path === '/api/v1/settings/channels' && opts.method === 'PUT') {
      const payload = JSON.parse(opts.body);
      if (payload.telegram_token === 'bad-tg') {
        throw new Error('Токен Telegram-бота отклонён сервером Telegram (HTTP 401). Проверьте токен у @BotFather.');
      }
      return { saved: true, restart_required: true };
    }
    if (path === '/api/v1/settings/channels/telegram/check') {
      return { ok: true, bot_username: 'flowops_tg_bot', metadata: { status: 'warning' }, message: 'Установлен webhook: https://example.invalid/hook' };
    }
    if (path === '/api/v1/settings/channels/max/check') {
      return { ok: false, message: 'Не удалось подключиться к серверу MAX. Проверьте сетевой доступ и адрес API.' };
    }
    if (path === '/api/v1/settings/channels/telegram' && opts.method === 'DELETE') {
      return { disabled: true };
    }
    if (path === '/api/v1/settings/builder') return { departments: [] };
    if (path === '/api/v1/settings/channels') return { configured: {}, channels: {} };
    return {};
  });

  // Invalid Telegram token surfaces Russian error in status badge and toast.
  h.inputs['#builder-telegram-token'].value = '  bad-tg  ';
  await h.fns.checkBuilderChannel('telegram');
  assert.match(h.cards.telegram.status.textContent, /Ошибка: Токен Telegram-бота отклонён/);
  assert.equal(h.cards.telegram.status.classList.contains('error'), true);
  assert.match(h.toasts.at(-1), /Токен Telegram-бота отклонён/);

  // Valid Telegram token saves trimmed value, clears input, and renders webhook warning.
  h.inputs['#builder-telegram-token'].value = ' 123456:AAValidTokenValue ';
  await h.fns.checkBuilderChannel('telegram');
  assert.equal(calls.find(c => c.method === 'PUT' && c.body.telegram_token === '123456:AAValidTokenValue') !== undefined, true);
  assert.equal(h.inputs['#builder-telegram-token'].value, '');
  assert.match(h.cards.telegram.status.textContent, /Предупреждение: Установлен webhook/);
  assert.equal(h.cards.telegram.status.classList.contains('warning'), true);
  assert.equal(h.cards.telegram.owner.textContent, 'Подключено: @flowops_tg_bot');

  // MAX check failure renders Russian error and toast.
  await h.fns.checkBuilderChannel('max');
  assert.match(h.cards.max.status.textContent, /Ошибка: Не удалось подключиться к серверу MAX/);
  assert.equal(h.cards.max.status.classList.contains('error'), true);

  // Disable Telegram resets channel and shows Russian toast.
  await h.fns.disableBuilderChannel('telegram');
  assert.equal(calls.some(c => c.path === '/api/v1/settings/channels/telegram' && c.method === 'DELETE'), true);
  assert.equal(h.toasts.at(-1), 'Канал отключён');
});

test('Email channel prefills non-secret hosts, verifies with empty password when connected, and validates host separator', async () => {
  const calls = [];
  const h = channelHarness(async (path, opts = {}) => {
    calls.push({ path, method: opts.method || 'GET', body: opts.body ? JSON.parse(opts.body) : null });
    if (path === '/api/v1/settings/builder') return { departments: [] };
    if (path === '/api/v1/settings/channels' && (!opts.method || opts.method === 'GET')) {
      return {
        configured: { mail_user: true, mail_imap_host: true, mail_smtp_host: true },
        channels: {
          email: {
            email_user: 'support@example.ru',
            mail_imap_host: 'imap.mail.ru:993',
            mail_smtp_host: 'smtp.mail.ru:465',
            status: 'connected'
          }
        }
      };
    }
    if (path === '/api/v1/settings/channels' && opts.method === 'PUT') {
      return { saved: true, restart_required: true };
    }
    if (path === '/api/v1/settings/channels/email/check') {
      return { ok: true, email_user: 'support@example.ru', metadata: { status: 'connected', mail_imap_host: 'imap.mail.ru:993', mail_smtp_host: 'smtp.mail.ru:465', email_user: 'support@example.ru' } };
    }
    return {};
  });

  await h.fns.loadBuilderSettings();
  assert.equal(h.inputs['#builder-mail-hosts'].value, 'imap.mail.ru:993 / smtp.mail.ru:465');
  assert.equal(h.inputs['#builder-mail-user'].value, 'support@example.ru');
  assert.match(h.inputs['#builder-mail-password'].placeholder, /Пароль сохранён/);
  assert.equal(h.cards.email.status.textContent, 'Подключён');

  // Checking already connected email with empty password skips PUT and calls /check directly.
  calls.length = 0;
  await h.fns.checkBuilderChannel('email');
  assert.equal(calls.length, 1);
  assert.equal(calls[0].path, '/api/v1/settings/channels/email/check');
  assert.equal(h.cards.email.status.textContent, 'Связь установлена');
  assert.equal(h.cards.email.status.classList.contains('configured'), true);

  // Saving connected email with unchanged hosts/user and empty password sends PUT (backend reuses saved password).
  calls.length = 0;
  await h.fns.saveBuilderChannel('email');
  assert.equal(calls[0].path, '/api/v1/settings/channels');
  assert.equal(calls[0].method, 'PUT');
  assert.equal(calls[0].body.mail_password, '');
  assert.equal(h.toasts.at(-1), 'Канал сохранён и перезапущен');

  // Missing "/" separator in hosts shows Russian validation error locally without calling API.
  calls.length = 0;
  h.inputs['#builder-mail-hosts'].value = 'imap.mail.ru:993';
  await h.fns.saveBuilderChannel('email');
  assert.equal(calls.length, 0);
  assert.match(h.cards.email.status.textContent, /Ошибка: Укажите адреса серверов IMAP и SMTP через «\/»/);
  assert.equal(h.cards.email.status.classList.contains('error'), true);
});
