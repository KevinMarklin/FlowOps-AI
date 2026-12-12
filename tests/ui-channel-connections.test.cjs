const test = require('node:test');
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const { resolve } = require('node:path');
const { runInNewContext } = require('node:vm');

const indexHTML = readFileSync(resolve(__dirname, '../web/index.html'), 'utf8');
const channelsJS = readFileSync(resolve(__dirname, '../web/channels-config.js'), 'utf8');
const superAdminHTML = readFileSync(resolve(__dirname, '../internal/platformadmin/ui/index.html'), 'utf8');

function makeElement(id = '') {
  const classes = new Set();
  const listeners = {};
  return {
    id,
    value: '',
    placeholder: '',
    textContent: '',
    innerHTML: '',
    checked: false,
    hidden: false,
    disabled: false,
    dataset: {},
    classList: {
      add: (c) => classes.add(c),
      remove: (c) => classes.delete(c),
      contains: (c) => classes.has(c),
      toggle: (c, force) => {
        const next = force !== undefined ? Boolean(force) : !classes.has(c);
        if (next) classes.add(c);
        else classes.delete(c);
      },
    },
    addEventListener(type, fn) {
      listeners[type] = listeners[type] || [];
      listeners[type].push(fn);
    },
    async trigger(type, event = {}) {
      for (const fn of listeners[type] || []) {
        await fn({ preventDefault() {}, stopImmediatePropagation() {}, target: this, currentTarget: this, ...event });
      }
    },
    querySelector(sel) {
      return this._children?.get(sel) || null;
    },
    closest() { return null; },
  };
}

test('web/index.html renders all 3 per-tenant channel cards and SuperAdmin health card', () => {
  for (const id of [
    'channel-telegram-enabled', 'channel-telegram-mode', 'builder-telegram-token',
    'channel-telegram-webhook-secret', 'channel-telegram-webhook-url',
    'channel-max-enabled', 'channel-max-mode', 'builder-max-token',
    'channel-max-webhook-secret', 'channel-max-webhook-url',
    'channel-email-enabled', 'builder-mail-hosts', 'builder-mail-user',
    'builder-mail-password', 'channel-email-from', 'channel-email-imap-folder', 'channel-email-tls',
  ]) {
    assert.ok(indexHTML.includes(`id="${id}"`), `expected #${id} in web/index.html`);
  }
  assert.match(indexHTML, /<script src="\/channels-config\.js\?v=1"><\/script>/);
  assert.match(superAdminHTML, /id="sa-health-channels-badge"/);
  assert.match(superAdminHTML, /id="sa-health-ch-errors"/);
});

test('web/channels-config.js masks secrets, preserves empty secret on partial save, and never touches web storage', async () => {
  const bySel = new Map();
  const reg = (sel, el = makeElement(sel)) => { bySel.set(sel, el); return el; };

  const tgCard = reg('[data-channel-card="telegram"]');
  tgCard._children = new Map();
  const tgStatus = makeElement('tg-status');
  const tgOwner = makeElement('tg-owner');
  const tgChecked = makeElement('tg-checked');
  const tgError = makeElement('tg-error');
  const tgDisable = makeElement('tg-disable');
  const tgWhWrap = makeElement('tg-wh-wrap');
  tgCard._children.set('.channel-status', tgStatus);
  tgCard._children.set('[data-channel-owner="telegram"]', tgOwner);
  tgCard._children.set('[data-channel-checked="telegram"]', tgChecked);
  tgCard._children.set('[data-channel-error="telegram"]', tgError);
  tgCard._children.set('[data-disable-channel]', tgDisable);
  tgCard._children.set('[data-webhook-url-wrap="telegram"]', tgWhWrap);

  const tgEnabled = reg('#channel-telegram-enabled');
  const tgMode = reg('#channel-telegram-mode');
  const tgToken = reg('#builder-telegram-token');
  const tgWhSecret = reg('#channel-telegram-webhook-secret');
  const tgWhURL = reg('#channel-telegram-webhook-url');
  const tgWhFields = reg('[data-webhook-fields="telegram"]');
  const tgRegWh = reg('#channel-telegram-register-webhook');

  const emailCard = reg('[data-channel-card="email"]');
  emailCard._children = new Map();
  emailCard._children.set('.channel-status', makeElement());
  emailCard._children.set('[data-channel-owner="email"]', makeElement());
  emailCard._children.set('[data-channel-checked="email"]', makeElement());
  emailCard._children.set('[data-channel-error="email"]', makeElement());
  emailCard._children.set('[data-disable-channel]', makeElement());
  reg('#channel-email-enabled');
  reg('#builder-mail-hosts');
  reg('#builder-mail-user');
  const emailPass = reg('#builder-mail-password');
  reg('#channel-email-from');
  reg('#channel-email-imap-folder');
  const emailTLS = reg('#channel-email-tls');
  emailTLS.checked = true;

  let storageTouched = false;
  const forbiddenStorage = {
    setItem() { storageTouched = true; },
    getItem() { return null; },
  };

  let lastPutBody = null;
  let lastTestBody = null;
  const windowObj = {
    FlowOpsSupport: {
      identity: () => 'admin-1',
      role: () => 'admin',
      notify: () => {},
      request: async (url, opts = {}) => {
        if (url === '/api/v1/channels' && !opts.method) {
          return {
            channels: [
              {
                id: 'ch-tg-1',
                channel_type: 'telegram',
                enabled: true,
                delivery_mode: 'webhook',
                public_config: { bot_username: 'campus_bot' },
                webhook_url: 'https://help.fa.ru/api/v1/webhooks/telegram/ch-tg-1',
                has_bot_token: true,
                bot_token_hint: '…9999',
                has_webhook_secret: true,
                status: 'connected',
                last_checked_at: '2026-12-12T08:00:00Z',
                last_error: '',
              },
              {
                id: 'ch-mail-1',
                channel_type: 'email',
                enabled: true,
                delivery_mode: 'imap_smtp',
                public_config: { imap_host: 'imap.fa.ru', imap_port: 993, smtp_host: 'smtp.fa.ru', smtp_port: 465, smtp_from: 'help@fa.ru', smtp_tls: true, imap_folder: 'INBOX' },
                smtp_username: 'help@fa.ru',
                has_smtp_password: true,
                status: 'error',
                last_error: 'Ошибка авторизации SMTP',
              },
            ],
          };
        }
        if (url === '/api/v1/channels/telegram' && opts.method === 'PUT') {
          lastPutBody = JSON.parse(opts.body);
          return {
            saved: true,
            channel: {
              id: 'ch-tg-1',
              channel_type: 'telegram',
              enabled: lastPutBody.enabled,
              delivery_mode: lastPutBody.delivery_mode,
              public_config: { bot_username: 'campus_bot' },
              webhook_url: 'https://help.fa.ru/api/v1/webhooks/telegram/ch-tg-1',
              has_bot_token: true,
              bot_token_hint: '…9999',
              has_webhook_secret: true,
              status: 'connected',
            },
          };
        }
        if (url === '/api/v1/channels/telegram/test' && opts.method === 'POST') {
          lastTestBody = JSON.parse(opts.body);
          return { ok: true, webhook_registered: true };
        }
        return {};
      },
    },
  };
  const documentObj = {
    readyState: 'complete',
    querySelector: (s) => bySel.get(s) || null,
    addEventListener() {},
  };

  runInNewContext(channelsJS, {
    window: windowObj,
    document: documentObj,
    localStorage: forbiddenStorage,
    sessionStorage: forbiddenStorage,
    navigator: { clipboard: { writeText: async () => {} } },
  });

  await windowObj.FlowOpsChannels.load();

  // Secret fields remain empty and show safe Russian placeholder.
  assert.equal(tgToken.value, '');
  assert.equal(tgToken.placeholder, windowObj.FlowOpsChannels.SECRET_KEEP_PLACEHOLDER);
  assert.equal(tgWhSecret.value, '');
  assert.equal(tgWhSecret.placeholder, windowObj.FlowOpsChannels.SECRET_KEEP_PLACEHOLDER);
  assert.equal(emailPass.value, '');
  assert.equal(emailPass.placeholder, windowObj.FlowOpsChannels.SECRET_KEEP_PLACEHOLDER);
  assert.equal(tgWhURL.value, 'https://help.fa.ru/api/v1/webhooks/telegram/ch-tg-1');
  assert.equal(tgWhWrap.hidden, false);
  assert.equal(tgStatus.textContent, 'Подключён');
  assert.match(tgOwner.textContent, /@campus_bot/);
  assert.match(tgOwner.textContent, /…9999/);

  // Switching to polling hides webhook fields; switching back reveals them.
  tgMode.value = 'polling';
  windowObj.FlowOpsChannels.syncModeVisibility('telegram');
  assert.equal(tgWhFields.hidden, true);
  tgMode.value = 'webhook';
  windowObj.FlowOpsChannels.syncModeVisibility('telegram');
  assert.equal(tgWhFields.hidden, false);

  // Saving with empty token/secret submits empty strings so backend keeps stored encrypted secrets.
  tgEnabled.checked = true;
  await windowObj.FlowOpsChannels.saveChannel('telegram');
  assert.equal(lastPutBody.bot_token, '');
  assert.equal(lastPutBody.webhook_secret, '');
  assert.equal(lastPutBody.delivery_mode, 'webhook');

  // Test endpoint passes register_webhook flag.
  tgRegWh.checked = true;
  await windowObj.FlowOpsChannels.testChannel('telegram');
  assert.deepEqual(lastTestBody, { register_webhook: true });

  // Clear wipes any in-memory values and never uses localStorage/sessionStorage.
  tgToken.value = 'temp-typed-secret';
  windowObj.FlowOpsChannels.clear();
  assert.equal(tgToken.value, '');
  assert.equal(storageTouched, false);
});
