(() => {
  'use strict';

  const $ = (s) => document.querySelector(s);
  const MAX_FILE_BYTES = 5 * 1024 * 1024;
  const ALLOWED_MIMES = new Set(['image/png', 'image/jpeg', 'application/pdf']);
  const STATUS_LABELS = {
    new: 'Новое',
    assigned_to_operator: 'Передано специалисту',
    awaiting_confirmation: 'Предложено решение',
    waiting_employee: 'Ожидает вашего ответа',
    in_progress: 'В работе',
    auto_resolved: 'Решено автоматически',
    resolved: 'Решено',
    closed: 'Закрыто',
  };
  const ROLE_LABELS = {
    employee: 'Вы',
    assistant: 'ИИ-помощник',
    operator: 'Специалист поддержки',
  };

  let state = {
    assetId: '',
    trackToken: '',
    assetData: null,
    otpEmail: '',
    verificationToken: '',
    verifiedEmail: '',
  };

  function esc(v) {
    return String(v ?? '').replace(/[&<>"']/g, (c) => ({
      '&': '&amp;',
      '<': '&lt;',
      '>': '&gt;',
      '"': '&quot;',
      "'": '&#39;',
    }[c]));
  }

  function showError(msg) {
    const el = $('#public-qr-error');
    if (!el) return;
    el.textContent = msg || '';
    el.hidden = !msg;
  }

  function showStatus(msg) {
    const el = $('#public-qr-status');
    if (!el) return;
    el.textContent = msg || '';
    el.hidden = !msg;
  }

  function openGate() {
    const gate = $('#public-qr-gate');
    const authGate = $('#auth-gate');
    if (gate) gate.hidden = false;
    if (authGate) authGate.hidden = true;
  }

  function closeGateToLogin() {
    const gate = $('#public-qr-gate');
    const authGate = $('#auth-gate');
    if (gate) gate.hidden = true;
    if (authGate && document.body.classList.contains('auth-required')) {
      authGate.hidden = false;
    }
    const url = new URL(window.location.href);
    url.searchParams.delete('track');
    if (window.history?.replaceState) {
      window.history.replaceState(null, '', url.toString());
    }
  }

  async function apiFetch(path, options = {}) {
    const res = await fetch(path, {
      credentials: 'omit',
      ...options,
    });
    const text = await res.text();
    let data = {};
    if (text) {
      try {
        data = JSON.parse(text);
      } catch {
        data = { error: text };
      }
    }
    if (!res.ok) {
      const err = new Error(data.error || `Ошибка запроса (${res.status})`);
      err.status = res.status;
      err.code = data.code || '';
      throw err;
    }
    return data;
  }

  function renderAssetCard(data) {
    const orgEl = $('#public-qr-org');
    if (orgEl) orgEl.textContent = data.organization_name || 'FlowOps AI';
    const titleEl = $('#public-qr-title');
    if (titleEl) titleEl.textContent = 'Обращение по QR-коду';

    const box = $('#public-qr-asset-box');
    const nameEl = $('#public-qr-asset-name');
    const unitEl = $('#public-qr-asset-unit');
    const descEl = $('#public-qr-asset-desc');
    const botBox = $('#public-qr-bot-links');
    const tgLink = $('#public-qr-telegram-link');
    const maxLink = $('#public-qr-max-link');

    if (nameEl) nameEl.textContent = data.asset?.name || 'Объект';
    if (unitEl) {
      unitEl.textContent = data.asset?.unit_name || '';
      unitEl.hidden = !data.asset?.unit_name;
    }
    if (descEl) {
      descEl.textContent = data.asset?.description || '';
      descEl.hidden = !data.asset?.description;
    }
    if (tgLink) {
      tgLink.href = data.telegram_url || '#';
      tgLink.hidden = !data.telegram_url;
    }
    if (maxLink) {
      maxLink.href = data.max_url || '#';
      maxLink.hidden = !data.max_url;
    }
    if (botBox) botBox.hidden = !data.telegram_url && !data.max_url;
    if (box) box.hidden = false;

    const otpSection = $('#public-qr-otp-section');
    const ticketForm = $('#public-qr-ticket-form');
    const verifiedBadge = $('#public-qr-verified-badge');

    if (data.requester_access_mode === 'email_domain_otp' && !state.verificationToken) {
      const domains = Array.isArray(data.allowed_domains) ? data.allowed_domains.join(', ') : '';
      const hint = $('#public-qr-otp-hint');
      if (hint) {
        hint.textContent = domains
          ? `Укажите корпоративную почту (${domains}), чтобы получить одноразовый 6-значный код.`
          : 'Укажите корпоративную почту, чтобы получить одноразовый 6-значный код.';
      }
      if (otpSection) otpSection.hidden = false;
      if (ticketForm) ticketForm.hidden = true;
    } else {
      if (otpSection) otpSection.hidden = true;
      if (ticketForm) ticketForm.hidden = false;
      if (verifiedBadge) {
        verifiedBadge.textContent = state.verifiedEmail
          ? `Корпоративная почта подтверждена: ${state.verifiedEmail}`
          : '';
        verifiedBadge.hidden = !state.verifiedEmail;
      }
    }
  }

  async function loadPublicAsset(assetId) {
    state.assetId = assetId;
    state.trackToken = '';
    showError('');
    showStatus('Загрузка информации об объекте…');
    try {
      const data = await apiFetch(`/api/v1/public/assets/${encodeURIComponent(assetId)}`);
      state.assetData = data;
      showStatus('');
      if (data.requester_access_mode === 'invite_only') {
        // Preserve standard login screen for invite-only workspaces.
        return false;
      }
      // If an authenticated staff session already finished loading, let app.js handle it.
      if (!document.body.classList.contains('auth-required')) {
        return false;
      }
      openGate();
      renderAssetCard(data);
      return true;
    } catch (err) {
      showStatus('');
      if (err.code === 'workspace_suspended' || err.status === 403) {
        if (document.body.classList.contains('auth-required')) {
          openGate();
          if ($('#public-qr-asset-box')) $('#public-qr-asset-box').hidden = true;
          if ($('#public-qr-otp-section')) $('#public-qr-otp-section').hidden = true;
          if ($('#public-qr-ticket-form')) $('#public-qr-ticket-form').hidden = true;
          showError(err.message);
          return true;
        }
      }
      return false;
    }
  }

  async function handleOTPRequest(event) {
    event.preventDefault();
    const emailInput = $('#public-qr-otp-email');
    const sendBtn = $('#public-qr-otp-send');
    const email = (emailInput?.value || '').trim();
    if (!email || !state.assetId) return;
    showError('');
    showStatus('Отправляем код подтверждения…');
    if (sendBtn) sendBtn.disabled = true;
    try {
      const res = await apiFetch(`/api/v1/public/assets/${encodeURIComponent(state.assetId)}/otp/request`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ email }),
      });
      state.otpEmail = res.email || email;
      const verifyForm = $('#public-qr-otp-verify-form');
      if (verifyForm) verifyForm.hidden = false;
      showStatus(`Код отправлен на ${state.otpEmail}. Введите 6 цифр из письма (действует 10 минут).`);
      $('#public-qr-otp-code')?.focus();
    } catch (err) {
      showStatus('');
      showError(err.message);
    } finally {
      if (sendBtn) sendBtn.disabled = false;
    }
  }

  async function handleOTPVerify(event) {
    event.preventDefault();
    const codeInput = $('#public-qr-otp-code');
    const verifyBtn = $('#public-qr-otp-verify');
    const code = (codeInput?.value || '').trim();
    const email = state.otpEmail || ($('#public-qr-otp-email')?.value || '').trim();
    if (!email || !code || !state.assetId) return;
    showError('');
    showStatus('Проверяем код…');
    if (verifyBtn) verifyBtn.disabled = true;
    try {
      const res = await apiFetch(`/api/v1/public/assets/${encodeURIComponent(state.assetId)}/otp/verify`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ email, code }),
      });
      state.verificationToken = res.verification_token || '';
      state.verifiedEmail = res.email || email;
      if (codeInput) codeInput.value = '';
      showStatus('');
      if (state.assetData) renderAssetCard(state.assetData);
      $('#public-qr-message')?.focus();
    } catch (err) {
      showStatus('');
      showError(err.message);
    } finally {
      if (verifyBtn) verifyBtn.disabled = false;
    }
  }

  async function handleTicketSubmit(event) {
    event.preventDefault();
    const form = $('#public-qr-ticket-form');
    const submitBtn = $('#public-qr-submit');
    const messageEl = $('#public-qr-message');
    const contactEl = $('#public-qr-contact');
    const fileEl = $('#public-qr-attachment');
    const message = (messageEl?.value || '').trim();
    if (!message || !state.assetId) {
      showError('Опишите проблему перед отправкой.');
      return;
    }
    const file = fileEl?.files?.[0] || null;
    if (file) {
      if (file.size > MAX_FILE_BYTES) {
        showError('Размер файла превышает 5 МБ.');
        return;
      }
      if (file.type && !ALLOWED_MIMES.has(file.type)) {
        showError('Разрешены только изображения PNG, JPEG или PDF.');
        return;
      }
    }

    showError('');
    showStatus('Отправляем обращение…');
    if (submitBtn) submitBtn.disabled = true;
    try {
      let fetchOpts;
      if (file && typeof FormData !== 'undefined') {
        const fd = new FormData();
        fd.append('message', message);
        if (contactEl?.value?.trim()) fd.append('contact_name', contactEl.value.trim());
        if (state.verificationToken) fd.append('verification_token', state.verificationToken);
        fd.append('attachment', file, file.name || 'photo.jpg');
        fetchOpts = { method: 'POST', body: fd };
      } else {
        const payload = { message };
        if (contactEl?.value?.trim()) payload.contact_name = contactEl.value.trim();
        if (state.verificationToken) payload.verification_token = state.verificationToken;
        fetchOpts = {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify(payload),
        };
      }

      const res = await apiFetch(`/api/v1/public/assets/${encodeURIComponent(state.assetId)}/tickets`, fetchOpts);
      showStatus('');
      if (form) form.hidden = true;
      const resultBox = $('#public-qr-result');
      const resultTitle = $('#public-qr-result-title');
      const resultMeta = $('#public-qr-result-meta');
      const resultAnswer = $('#public-qr-result-answer');
      const trackInput = $('#public-qr-track-link-input');
      const openTrack = $('#public-qr-open-track');

      if (resultTitle) resultTitle.textContent = `Обращение #${Number(res.ticket_id)} принято`;
      if (resultMeta) {
        const parts = [`Статус: ${STATUS_LABELS[res.status] || res.status}`];
        if (res.department) parts.push(`Отдел: ${res.department}`);
        if (res.attachment_saved) parts.push('Вложение прикреплено');
        resultMeta.textContent = parts.join(' · ');
      }
      if (resultAnswer) {
        if (res.rag_answer) {
          resultAnswer.textContent = res.rag_answer;
          resultAnswer.hidden = false;
        } else {
          resultAnswer.hidden = true;
        }
      }
      const trackUrl = res.tracking_url || `/?track=${encodeURIComponent(res.tracking_token || '')}`;
      if (trackInput) trackInput.value = trackUrl;
      if (openTrack) {
        openTrack.href = trackUrl;
        openTrack.dataset.trackToken = res.tracking_token || '';
      }
      if (resultBox) resultBox.hidden = false;
    } catch (err) {
      showStatus('');
      showError(err.message);
    } finally {
      if (submitBtn) submitBtn.disabled = false;
    }
  }

  async function loadPublicTracker(token) {
    state.trackToken = token;
    state.assetId = '';
    openGate();
    if ($('#public-qr-asset-box')) $('#public-qr-asset-box').hidden = true;
    if ($('#public-qr-otp-section')) $('#public-qr-otp-section').hidden = true;
    if ($('#public-qr-ticket-form')) $('#public-qr-ticket-form').hidden = true;
    if ($('#public-qr-result')) $('#public-qr-result').hidden = true;
    showError('');
    showStatus('Загрузка статуса обращения…');
    try {
      const data = await apiFetch(`/api/v1/public/tickets/${encodeURIComponent(token)}`);
      showStatus('');
      if ($('#public-qr-org')) $('#public-qr-org').textContent = data.organization_name || 'FlowOps AI';
      if ($('#public-qr-title')) $('#public-qr-title').textContent = `Обращение #${Number(data.ticket_id)}`;
      if ($('#public-qr-tracker-title')) $('#public-qr-tracker-title').textContent = data.subject || `Обращение #${Number(data.ticket_id)}`;
      if ($('#public-qr-tracker-meta')) {
        $('#public-qr-tracker-meta').textContent = `Статус: ${STATUS_LABELS[data.status] || data.status} · Отдел: ${data.department || 'Не назначен'}`;
      }
      const assetEl = $('#public-qr-tracker-asset');
      if (assetEl) {
        assetEl.textContent = data.asset?.name ? `Объект: ${data.asset.name}` : '';
        assetEl.hidden = !data.asset?.name;
      }
      const replyEl = $('#public-qr-tracker-reply');
      if (replyEl) {
        const replyText = data.operator_reply || data.rag_answer || '';
        replyEl.textContent = replyText;
        replyEl.hidden = !replyText;
      }
      const msgsEl = $('#public-qr-tracker-messages');
      if (msgsEl) {
        const msgs = Array.isArray(data.messages) ? data.messages : [];
        msgsEl.innerHTML = msgs.length
          ? msgs.map((m) => `<article class="public-qr-msg" data-role="${esc(m.role)}"><div class="public-qr-msg-role">${esc(ROLE_LABELS[m.role] || m.role)}</div><div class="public-qr-msg-body">${esc(m.body)}</div></article>`).join('')
          : '<p class="muted">Ответ специалиста появится здесь.</p>';
      }
      const attEl = $('#public-qr-tracker-attachments');
      if (attEl) {
        const atts = Array.isArray(data.attachments) ? data.attachments : [];
        attEl.textContent = atts.length ? `Вложения: ${atts.map((a) => a.filename).join(', ')}` : '';
        attEl.hidden = atts.length === 0;
      }
      if ($('#public-qr-tracker')) $('#public-qr-tracker').hidden = false;
      return true;
    } catch (err) {
      showStatus('');
      if ($('#public-qr-tracker')) $('#public-qr-tracker').hidden = true;
      showError(err.message);
      return false;
    }
  }

  function init() {
    $('#public-qr-to-login')?.addEventListener('click', closeGateToLogin);
    $('#public-qr-otp-request-form')?.addEventListener('submit', handleOTPRequest);
    $('#public-qr-otp-verify-form')?.addEventListener('submit', handleOTPVerify);
    $('#public-qr-ticket-form')?.addEventListener('submit', handleTicketSubmit);
    $('#public-qr-copy-track')?.addEventListener('click', async () => {
      const value = $('#public-qr-track-link-input')?.value || '';
      if (!value) return;
      try {
        await navigator.clipboard.writeText(value);
        showStatus('Ссылка скопирована. Сохраните её для проверки статуса заявки.');
      } catch {
        showStatus('Скопируйте ссылку вручную из поля выше.');
      }
    });
    $('#public-qr-open-track')?.addEventListener('click', (event) => {
      const token = event.currentTarget?.dataset?.trackToken || '';
      if (!token) return;
      event.preventDefault();
      loadPublicTracker(token);
    });
    $('#public-qr-tracker-refresh')?.addEventListener('click', () => {
      if (state.trackToken) loadPublicTracker(state.trackToken);
    });

    // If an already-authenticated user's session finishes initializing, hide the
    // public asset gate so the workspace intake handles the asset context.
    if (typeof MutationObserver !== 'undefined' && document.body) {
      const observer = new MutationObserver(() => {
        if (!document.body.classList.contains('auth-required') && !state.trackToken) {
          const gate = $('#public-qr-gate');
          if (gate) gate.hidden = true;
        }
      });
      observer.observe(document.body, { attributes: true, attributeFilter: ['class'] });
    }

    const params = new URLSearchParams(window.location.search);
    const track = (params.get('track') || '').trim();
    const asset = (params.get('asset') || '').trim();
    if (track) {
      loadPublicTracker(track);
    } else if (asset && document.body.classList.contains('auth-required')) {
      loadPublicAsset(asset);
    }
  }

  window.FlowOpsPublicQR = {
    init,
    loadPublicAsset,
    loadPublicTracker,
    closeGateToLogin,
    _state: () => state,
  };

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', init);
  } else {
    init();
  }
})();
