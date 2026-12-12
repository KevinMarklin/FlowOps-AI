(() => {
  'use strict';

  const $ = (s, root = document) => root.querySelector(s);
  const api = () => window.FlowOpsSupport;
  const SECRET_KEEP_PLACEHOLDER = 'Секрет сохранён — оставьте пустым, чтобы не менять';
  const STATUS_LABELS = {
    connected: 'Подключён',
    error: 'Ошибка',
    paused: 'На паузе',
    unconfigured: 'Не настроен',
  };

  let channelsMap = {};
  let loadEpoch = 0;

  function formatCheckedAt(iso) {
    if (!iso) return '';
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return '';
    return 'Проверено: ' + d.toLocaleString('ru-RU', {
      day: '2-digit', month: '2-digit', year: 'numeric',
      hour: '2-digit', minute: '2-digit',
    });
  }

  function parseHostPortPair(raw, defaultPort) {
    const trimmed = String(raw ?? '').trim();
    if (!trimmed) return { host: '', port: defaultPort };
    const idx = trimmed.lastIndexOf(':');
    if (idx > 0 && idx < trimmed.length - 1 && !trimmed.includes(']')) {
      const port = Number.parseInt(trimmed.slice(idx + 1), 10);
      if (Number.isFinite(port) && port > 0 && port <= 65535) {
        return { host: trimmed.slice(0, idx).trim(), port };
      }
    }
    return { host: trimmed, port: defaultPort };
  }

  function syncModeVisibility(type) {
    if (type !== 'telegram' && type !== 'max') return;
    const mode = $(`#channel-${type}-mode`)?.value || 'webhook';
    const fields = $(`[data-webhook-fields="${type}"]`);
    if (fields) fields.hidden = mode !== 'webhook';
  }

  function renderChannelCard(view) {
    const type = view.channel_type;
    const card = $(`[data-channel-card="${type}"]`);
    if (!card) return;
    channelsMap[type] = view;
    card.dataset.configured = (view.status === 'connected' || view.enabled || view.has_bot_token || view.has_smtp_password) ? 'true' : 'false';

    const statusEl = $('.channel-status', card);
    if (statusEl) {
      const label = STATUS_LABELS[view.status] || 'Не настроен';
      statusEl.textContent = label;
      statusEl.classList.toggle('configured', view.status === 'connected');
      statusEl.classList.toggle('error', view.status === 'error');
      statusEl.classList.toggle('warning', view.status === 'paused');
    }

    const ownerEl = $(`[data-channel-owner="${type}"]`, card);
    if (ownerEl) {
      const parts = [];
      if (view.public_config?.bot_username) parts.push(`@${view.public_config.bot_username}`);
      else if (view.public_config?.bot_name) parts.push(view.public_config.bot_name);
      else if (view.smtp_username || view.public_config?.smtp_from) parts.push(view.smtp_username || view.public_config.smtp_from);
      if (view.bot_token_hint) parts.push(`токен ${view.bot_token_hint}`);
      if (view.using_env_fallback) parts.push('глобальный .env');
      ownerEl.textContent = parts.length ? `Подключено: ${parts.join(' · ')}` : '';
    }

    const checkedEl = $(`[data-channel-checked="${type}"]`, card);
    if (checkedEl) {
      const txt = formatCheckedAt(view.last_checked_at);
      checkedEl.textContent = txt;
      checkedEl.hidden = !txt;
    }

    const errEl = $(`[data-channel-error="${type}"]`, card);
    if (errEl) {
      const msg = view.last_error || '';
      errEl.textContent = msg;
      errEl.hidden = !msg;
    }

    const enabledEl = $(`#channel-${type}-enabled`);
    if (enabledEl) enabledEl.checked = Boolean(view.enabled);

    if (type === 'telegram' || type === 'max') {
      const modeEl = $(`#channel-${type}-mode`);
      if (modeEl) modeEl.value = view.delivery_mode || 'webhook';
      syncModeVisibility(type);

      const tokenEl = $(type === 'telegram' ? '#builder-telegram-token' : '#builder-max-token');
      if (tokenEl) {
        tokenEl.value = '';
        tokenEl.placeholder = view.has_bot_token
          ? SECRET_KEEP_PLACEHOLDER
          : (type === 'telegram' ? '123456:ABC…' : 'Токен MAX');
      }
      const whSecretEl = $(`#channel-${type}-webhook-secret`);
      if (whSecretEl) {
        whSecretEl.value = '';
        whSecretEl.placeholder = view.has_webhook_secret
          ? SECRET_KEEP_PLACEHOLDER
          : 'Сгенерируется автоматически при сохранении';
      }
      const whWrap = $(`[data-webhook-url-wrap="${type}"]`, card);
      const whInput = $(`#channel-${type}-webhook-url`);
      if (whInput) whInput.value = view.webhook_url || '';
      if (whWrap) whWrap.hidden = !view.webhook_url;
    } else if (type === 'email') {
      const pub = view.public_config || {};
      const imapHost = pub.imap_host ? (pub.imap_host.includes(':') ? pub.imap_host : `${pub.imap_host}:${pub.imap_port || 993}`) : '';
      const smtpHost = pub.smtp_host ? (pub.smtp_host.includes(':') ? pub.smtp_host : `${pub.smtp_host}:${pub.smtp_port || 465}`) : '';
      const hostsEl = $('#builder-mail-hosts');
      if (hostsEl && (imapHost || smtpHost)) {
        hostsEl.value = `${imapHost} / ${smtpHost}`.replace(/^ \/ | \/ $/g, '');
      }
      const userEl = $('#builder-mail-user');
      if (userEl && (view.smtp_username || view.imap_username)) {
        userEl.value = view.smtp_username || view.imap_username;
      }
      const passEl = $('#builder-mail-password');
      if (passEl) {
        passEl.value = '';
        passEl.placeholder = (view.has_smtp_password || view.has_imap_password)
          ? SECRET_KEEP_PLACEHOLDER
          : 'Пароль приложения';
      }
      const fromEl = $('#channel-email-from');
      if (fromEl && pub.smtp_from) fromEl.value = pub.smtp_from;
      const folderEl = $('#channel-email-imap-folder');
      if (folderEl) folderEl.value = pub.imap_folder || 'INBOX';
      const tlsEl = $('#channel-email-tls');
      if (tlsEl) tlsEl.checked = pub.smtp_tls !== false;
    }

    const disableBtn = $('[data-disable-channel]', card);
    if (disableBtn) disableBtn.hidden = !view.enabled;
  }

  function buildPayload(type) {
    const enabled = Boolean($(`#channel-${type}-enabled`)?.checked);
    if (type === 'telegram' || type === 'max') {
      const mode = $(`#channel-${type}-mode`)?.value || 'webhook';
      const tokenVal = ($(type === 'telegram' ? '#builder-telegram-token' : '#builder-max-token')?.value || '').trim();
      const secretVal = ($(`#channel-${type}-webhook-secret`)?.value || '').trim();
      const prev = channelsMap[type] || {};
      return {
        enabled: enabled || Boolean(tokenVal),
        delivery_mode: mode,
        public_config: {
          bot_username: prev.public_config?.bot_username || '',
          bot_name: prev.public_config?.bot_name || '',
        },
        bot_token: tokenVal,
        webhook_secret: secretVal,
      };
    }
    const rawHosts = ($('#builder-mail-hosts')?.value || '').trim();
    const parts = rawHosts.split('/').map((s) => s.trim());
    const imapParsed = parseHostPortPair(parts[0] || '', 993);
    const smtpParsed = parseHostPortPair(parts[1] || '', 465);
    const userVal = ($('#builder-mail-user')?.value || '').trim();
    const passVal = $('#builder-mail-password')?.value || '';
    const fromVal = ($('#channel-email-from')?.value || '').trim() || userVal;
    const folderVal = ($('#channel-email-imap-folder')?.value || '').trim() || 'INBOX';
    const tlsVal = $('#channel-email-tls') ? Boolean($('#channel-email-tls').checked) : true;
    return {
      enabled: enabled || Boolean(imapParsed.host && smtpParsed.host && userVal),
      delivery_mode: 'imap_smtp',
      public_config: {
        imap_host: imapParsed.host,
        imap_port: imapParsed.port,
        imap_folder: folderVal,
        smtp_host: smtpParsed.host,
        smtp_port: smtpParsed.port,
        smtp_from: fromVal,
        smtp_tls: tlsVal,
      },
      smtp_username: userVal,
      smtp_password: passVal,
      imap_username: userVal,
      imap_password: passVal,
    };
  }

  async function load() {
    if (!api()?.identity?.() || api()?.role?.() !== 'admin') return;
    const epoch = ++loadEpoch;
    try {
      const data = await api().request('/api/v1/channels');
      if (epoch !== loadEpoch) return;
      const list = Array.isArray(data?.channels) ? data.channels : [];
      for (const view of list) {
        renderChannelCard(view);
      }
    } catch {
      // Non-admins or offline unit tests fall back cleanly.
    }
  }

  async function saveChannel(type) {
    const card = $(`[data-channel-card="${type}"]`);
    const errEl = card ? $(`[data-channel-error="${type}"]`, card) : null;
    if (errEl) { errEl.textContent = ''; errEl.hidden = true; }
    if (type === 'email') {
      const rawHosts = ($('#builder-mail-hosts')?.value || '').trim();
      if (rawHosts && (!rawHosts.includes('/') || rawHosts.split('/').some((p) => !p.trim()))) {
        const msg = 'Укажите адреса IMAP и SMTP через «/», например: imap.mail.ru:993 / smtp.mail.ru:465.';
        if (errEl) { errEl.textContent = msg; errEl.hidden = false; }
        api()?.notify?.(msg);
        return false;
      }
    }
    const payload = buildPayload(type);
    try {
      const res = await api().request(`/api/v1/channels/${encodeURIComponent(type)}`, {
        method: 'PUT',
        body: JSON.stringify(payload),
      });
      if (res?.channel) renderChannelCard(res.channel);
      api()?.notify?.('Настройки канала сохранены и применены без перезапуска сервера');
      return true;
    } catch (err) {
      if (errEl) { errEl.textContent = err.message; errEl.hidden = false; }
      api()?.notify?.(err.message);
      return false;
    }
  }

  async function testChannel(type) {
    const card = $(`[data-channel-card="${type}"]`);
    const errEl = card ? $(`[data-channel-error="${type}"]`, card) : null;
    if (errEl) { errEl.textContent = ''; errEl.hidden = true; }

    // If the user typed a fresh secret or toggled settings, save before testing.
    const hasNewSecret = type === 'email'
      ? Boolean($('#builder-mail-password')?.value)
      : Boolean($(type === 'telegram' ? '#builder-telegram-token' : '#builder-max-token')?.value.trim()) ||
        Boolean($(`#channel-${type}-webhook-secret`)?.value.trim());
    if (hasNewSecret || !channelsMap[type]?.id) {
      const saved = await saveChannel(type);
      if (!saved) return;
    }

    const registerWebhook = (type === 'telegram' || type === 'max') &&
      Boolean($(`#channel-${type}-register-webhook`)?.checked);
    try {
      const res = await api().request(`/api/v1/channels/${encodeURIComponent(type)}/test`, {
        method: 'POST',
        body: JSON.stringify({ register_webhook: registerWebhook }),
      });
      if (res?.channel) renderChannelCard(res.channel);
      if (res?.ok) {
        api()?.notify?.(res.webhook_registered ? 'Подключение проверено и webhook зарегистрирован' : 'Подключение проверено успешно');
      } else {
        api()?.notify?.(res?.message || 'Проверка подключения завершилась с ошибкой');
      }
    } catch (err) {
      if (errEl) { errEl.textContent = err.message; errEl.hidden = false; }
      api()?.notify?.(err.message);
    }
  }

  async function disableChannel(type) {
    try {
      await api().request(`/api/v1/channels/${encodeURIComponent(type)}`, { method: 'DELETE' });
      await load();
      api()?.notify?.('Канал отключён');
    } catch (err) {
      api()?.notify?.(err.message);
    }
  }

  function clear() {
    loadEpoch++;
    channelsMap = {};
    for (const sel of [
      '#builder-telegram-token', '#channel-telegram-webhook-secret', '#channel-telegram-webhook-url',
      '#builder-max-token', '#channel-max-webhook-secret', '#channel-max-webhook-url',
      '#builder-mail-hosts', '#builder-mail-user', '#builder-mail-password', '#channel-email-from',
    ]) {
      const el = $(sel);
      if (el) el.value = '';
    }
  }

  function init() {
    for (const type of ['telegram', 'max']) {
      $(`#channel-${type}-mode`)?.addEventListener('change', () => syncModeVisibility(type));
    }
    const section = $('[data-settings-section="connections"]');
    if (!section) return;
    section.addEventListener('click', async (event) => {
      const copyBtn = event.target.closest('[data-copy-webhook]');
      if (copyBtn) {
        const type = copyBtn.dataset.copyWebhook;
        const val = $(`#channel-${type}-webhook-url`)?.value || '';
        if (!val) return;
        try {
          await navigator.clipboard.writeText(val);
          api()?.notify?.('URL вебхука скопирован');
        } catch {
          api()?.notify?.('Скопируйте URL вебхука вручную');
        }
        return;
      }
      const saveBtn = event.target.closest('[data-save-channel]');
      if (saveBtn) {
        event.stopImmediatePropagation();
        await saveChannel(saveBtn.dataset.saveChannel);
        return;
      }
      const testBtn = event.target.closest('[data-test-channel]');
      if (testBtn) {
        event.stopImmediatePropagation();
        await testChannel(testBtn.dataset.testChannel);
        return;
      }
      const disableBtn = event.target.closest('[data-disable-channel]');
      if (disableBtn) {
        event.stopImmediatePropagation();
        await disableChannel(disableBtn.dataset.disableChannel);
      }
    }, true);
  }

  window.FlowOpsChannels = {
    load,
    saveChannel,
    testChannel,
    disableChannel,
    renderChannelCard,
    buildPayload,
    clear,
    syncModeVisibility,
    SECRET_KEEP_PLACEHOLDER,
  };

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', init);
  } else {
    init();
  }
})();
