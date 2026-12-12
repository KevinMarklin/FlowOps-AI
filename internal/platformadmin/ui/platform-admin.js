(() => {
  const CSRF_COOKIE = 'flowops_platform_csrf';
  const CSRF_HEADER = 'X-Platform-CSRF-Token';

  const statusLabels = {
    active: { text: 'Активна', tone: 'ok' },
    pilot: { text: 'Пилот', tone: 'accent' },
    suspended: { text: 'Приостановлена', tone: 'danger' }
  };

  const pilotStageLabels = {
    audit: { text: 'Аудит', tone: 'neutral' },
    shadow: { text: 'Теневой режим', tone: 'warn' },
    active: { text: 'Активный', tone: 'ok' },
    paused: { text: 'Пауза', tone: 'neutral' }
  };

  const orgTypeLabels = {
    education: 'Учебное заведение',
    financial_university: 'Финансовый университет',
    it_company: 'IT-компания',
    bank: 'Банк',
    medical: 'Медицина',
    manufacturing: 'Производство',
    retail: 'Ритейл',
    logistics: 'Логистика',
    bakery: 'Пекарня',
    other: 'Другая организация',
    blank: 'Пустой шаблон'
  };

  const auditEventLabels = {
    LOGIN_SUCCESS: 'Успешный вход',
    LOGIN_FAILED: 'Ошибка входа',
    LOGIN_RATE_LIMITED: 'Ограничение частоты входа',
    LOGOUT: 'Выход из системы',
    WORKSPACE_UPDATED: 'Обновление организации',
    PROVISIONING_KEY_CREATED: 'Выпуск ключа активации',
    PROVISIONING_KEY_REVOKED: 'Отзыв ключа активации',
    PROVISIONING_KEY_USED: 'Использование ключа активации',
    ADMIN_CREATED: 'Создание суперадмина (CLI)',
    ADMIN_DISABLED: 'Отключение суперадмина (CLI)',
    ADMIN_TOTP_RESET: 'Сброс 2FA суперадмина (CLI)'
  };

  const tabTitles = {
    workspaces: 'Организации',
    keys: 'Ключи активации',
    monitoring: 'Мониторинг и аудит'
  };

  const state = {
    admin: null,
    csrfToken: '',
    activeTab: 'workspaces',
    workspaces: [],
    keys: [],
    audit: [],
    health: null,
    editingTenantId: ''
  };

  // Kept strictly in closure memory, never persisted to Web Storage,
  // and wiped immediately on modal close, tab switch, logout, or pagehide.
  let revealedRawKey = '';

  const $ = (selector, root = document) => root?.querySelector?.(selector) || null;
  const $$ = (selector, root = document) => Array.from(root?.querySelectorAll?.(selector) || []);

  function escapeHTML(value) {
    return String(value ?? '').replace(/[&<>"']/g, ch => ({
      '&': '&amp;',
      '<': '&lt;',
      '>': '&gt;',
      '"': '&quot;',
      "'": '&#39;'
    }[ch]));
  }

  function readCookie(name) {
    const raw = String(document.cookie || '');
    if (!raw) return '';
    for (const part of raw.split(';')) {
      const idx = part.indexOf('=');
      if (idx < 0) continue;
      if (part.slice(0, idx).trim() === name) {
        try {
          return decodeURIComponent(part.slice(idx + 1).trim());
        } catch {
          return part.slice(idx + 1).trim();
        }
      }
    }
    return '';
  }

  function currentCSRFToken() {
    return readCookie(CSRF_COOKIE) || state.csrfToken || '';
  }

  function formatNumber(value) {
    const n = Number(value) || 0;
    try {
      return new Intl.NumberFormat('ru-RU').format(n);
    } catch {
      return String(n);
    }
  }

  function formatMoneyRub(value) {
    const n = Number(value) || 0;
    if (n <= 0) return '0 ₽';
    return `${formatNumber(n)} ₽`;
  }

  function formatDateTime(iso) {
    if (!iso) return '—';
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return String(iso);
    try {
      return new Intl.DateTimeFormat('ru-RU', {
        year: 'numeric',
        month: '2-digit',
        day: '2-digit',
        hour: '2-digit',
        minute: '2-digit'
      }).format(d);
    } catch {
      return d.toISOString().slice(0, 16).replace('T', ' ');
    }
  }

  function isoToDateTimeLocalUTC(iso) {
    if (!iso) return '';
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return '';
    return d.toISOString().slice(0, 16);
  }

  function dateTimeLocalUTCToISO(val) {
    const trimmed = String(val || '').trim();
    if (!trimmed) return null;
    const d = new Date(trimmed.endsWith('Z') ? trimmed : `${trimmed}:00Z`);
    if (Number.isNaN(d.getTime())) return null;
    return d.toISOString();
  }

  function badgeMarkup(label, tone = 'neutral') {
    return `<span class="sa-badge sa-badge-${escapeHTML(tone)}">${escapeHTML(label)}</span>`;
  }

  function showGlobalMessage(message, isError = false) {
    const okEl = $('#sa-global-status');
    const errEl = $('#sa-global-error');
    if (okEl) {
      okEl.hidden = isError || !message;
      okEl.textContent = !isError ? message : '';
    }
    if (errEl) {
      errEl.hidden = !isError || !message;
      errEl.textContent = isError ? message : '';
    }
  }

  function clearGlobalMessages() {
    showGlobalMessage('', false);
  }

  function showLoginError(message) {
    const el = $('#sa-login-error');
    if (!el) return;
    el.textContent = message || '';
    el.hidden = !message;
  }

  function applyTheme(theme) {
    const resolved = theme === 'dark' ? 'dark' : 'light';
    document.documentElement.dataset.theme = resolved;
    try { localStorage.setItem('flowops_theme', resolved); } catch {}
    const btn = $('#sa-theme-toggle');
    if (btn) {
      btn.setAttribute('aria-pressed', String(resolved === 'dark'));
      btn.textContent = resolved === 'dark' ? 'Светлая тема' : 'Тёмная тема';
    }
    const loginBtn = $('#sa-login-theme-toggle');
    if (loginBtn) {
      loginBtn.textContent = resolved === 'dark' ? 'Светлая тема' : 'Тёмная тема';
    }
  }

  function toggleTheme() {
    const next = document.documentElement.dataset.theme === 'dark' ? 'light' : 'dark';
    applyTheme(next);
  }

  function clearRevealedKey() {
    revealedRawKey = '';
    const input = $('#sa-revealed-key');
    if (input) {
      input.value = '';
      input.removeAttribute('value');
    }
    const meta = $('#sa-revealed-key-meta');
    if (meta) meta.textContent = '';
    const copyStatus = $('#sa-copy-key-status');
    if (copyStatus) copyStatus.textContent = '';
    const dialog = $('#sa-key-dialog');
    if (dialog?.open && typeof dialog.close === 'function') {
      dialog.close();
    }
  }

  function showRevealedKey(keyMeta, rawKey) {
    revealedRawKey = String(rawKey || '');
    const input = $('#sa-revealed-key');
    if (input) input.value = revealedRawKey;
    const meta = $('#sa-revealed-key-meta');
    if (meta) {
      const hint = keyMeta?.org_name_hint ? `${keyMeta.org_name_hint} · ` : '';
      const orgType = orgTypeLabels[keyMeta?.organization_type] || keyMeta?.organization_type || '';
      meta.textContent = `${hint}${orgType} · до ${formatDateTime(keyMeta?.expires_at)}`;
    }
    const copyStatus = $('#sa-copy-key-status');
    if (copyStatus) copyStatus.textContent = '';
    const dialog = $('#sa-key-dialog');
    if (dialog) {
      if (typeof dialog.showModal === 'function') dialog.showModal();
      else dialog.open = true;
    }
  }

  function setAuthenticatedUI(admin) {
    state.admin = admin;
    const authed = Boolean(admin);
    document.body.classList.toggle('sa-auth-required', !authed);
    const gate = $('#sa-login-gate');
    const topbar = $('#sa-topbar');
    const main = $('#sa-main');
    if (gate) gate.hidden = authed;
    if (topbar) topbar.hidden = !authed;
    if (main) main.hidden = !authed;
    const identity = $('#sa-admin-email');
    if (identity) identity.textContent = admin?.email || '';
    if (!authed) {
      clearRevealedKey();
      state.csrfToken = '';
      state.workspaces = [];
      state.keys = [];
      state.audit = [];
      state.health = null;
      state.editingTenantId = '';
      const wsDialog = $('#sa-workspace-dialog');
      if (wsDialog?.open && typeof wsDialog.close === 'function') wsDialog.close();
    }
  }

  async function apiRequest(path, { method = 'GET', body } = {}) {
    const upper = method.toUpperCase();
    const headers = {};
    if (body !== undefined) {
      headers['Content-Type'] = 'application/json';
    }
    if (upper === 'POST' || upper === 'PATCH' || upper === 'PUT' || upper === 'DELETE') {
      const token = currentCSRFToken();
      if (token) headers[CSRF_HEADER] = token;
    }
    const response = await fetch(`/platform-admin/api${path}`, {
      method: upper,
      credentials: 'same-origin',
      cache: 'no-store',
      headers,
      body: body !== undefined ? JSON.stringify(body) : undefined
    });
    const data = await response.json().catch(() => ({}));
    if (response.status === 401 && path !== '/login') {
      setAuthenticatedUI(null);
      showLoginError('Сессия суперадминистратора истекла. Войдите снова.');
      const err = new Error(data.error || 'Требуется авторизация');
      err.status = 401;
      throw err;
    }
    if (!response.ok && !(path === '/health' && response.status === 503 && data && data.database)) {
      const err = new Error(data.error || `Ошибка запроса (${response.status})`);
      err.status = response.status;
      err.data = data;
      throw err;
    }
    return data;
  }

  function closeMobileNav(returnFocus = false) {
    const shell = $('#sa-main');
    const toggle = $('#sa-mobile-nav-toggle');
    if (!shell || !toggle) return;
    shell.classList.remove('nav-open');
    toggle.setAttribute('aria-expanded', 'false');
    if (returnFocus) toggle.focus();
  }

  function switchTab(tabName) {
    if (!tabTitles[tabName]) return;
    if (state.activeTab !== tabName) {
      clearRevealedKey();
    }
    state.activeTab = tabName;
    clearGlobalMessages();

    $$('.sa-tab').forEach(btn => {
      const active = btn.dataset.saTab === tabName;
      btn.classList.toggle('active', active);
      if (active) btn.setAttribute('aria-current', 'page');
      else btn.removeAttribute('aria-current');
    });

    Object.keys(tabTitles).forEach(name => {
      const view = $(`#sa-view-${name}`);
      if (!view) return;
      const active = name === tabName;
      view.hidden = !active;
      view.classList.toggle('active', active);
    });

    const toggleLabel = $('#sa-mobile-nav-toggle span');
    if (toggleLabel) toggleLabel.textContent = `Разделы: ${tabTitles[tabName]}`;
    closeMobileNav(false);

    if (state.admin) {
      if (tabName === 'workspaces') loadWorkspaces();
      else if (tabName === 'keys') loadProvisioningKeys();
      else if (tabName === 'monitoring') loadMonitoring();
    }
  }

  /* ---- Tab 1: Workspaces ---- */
  function renderWorkspaces() {
    const tbody = $('#sa-workspaces-body');
    const count = $('#sa-workspaces-count');
    if (count) count.textContent = `Всего: ${state.workspaces.length}`;
    if (!tbody) return;
    if (!state.workspaces.length) {
      tbody.innerHTML = '<tr><td colspan="7" class="sa-empty">Организаций пока нет.</td></tr>';
      return;
    }
    tbody.innerHTML = state.workspaces.map(ws => {
      const st = statusLabels[ws.status] || { text: ws.status, tone: 'neutral' };
      const stage = pilotStageLabels[ws.pilot_stage] || { text: ws.pilot_stage, tone: 'neutral' };
      const orgType = orgTypeLabels[ws.organization_type] || ws.organization_type || '';
      const t30 = ws.tickets_last_30d ?? ws.tickets_total ?? 0;
      const aiToday = Number(ws.ai_calls_today) || 0;
      const aiLimit = Number(ws.daily_ai_limit) || 0;
      return `<tr class="sa-row-clickable" data-tenant-id="${escapeHTML(ws.tenant_id)}">
        <td>
          <span class="sa-cell-primary">${escapeHTML(ws.name)}</span>
          <span class="sa-cell-sub sa-mono">${escapeHTML(ws.tenant_id)}${orgType ? ` · ${escapeHTML(orgType)}` : ''}</span>
        </td>
        <td>${badgeMarkup(st.text, st.tone)}</td>
        <td>${badgeMarkup(stage.text, stage.tone)}</td>
        <td class="sa-num sa-tabular">${escapeHTML(formatNumber(t30))}<span class="sa-cell-sub">всего ${escapeHTML(formatNumber(ws.tickets_total))}</span></td>
        <td class="sa-num sa-tabular">${escapeHTML(formatNumber(aiToday))} / ${escapeHTML(formatNumber(aiLimit))}</td>
        <td class="sa-num sa-tabular">${escapeHTML(formatMoneyRub(ws.monthly_budget_rub))}</td>
        <td class="sa-num"><button type="button" class="sa-button sa-button-secondary sa-button-compact" data-edit-workspace="${escapeHTML(ws.tenant_id)}">Управлять</button></td>
      </tr>`;
    }).join('');
  }

  async function loadWorkspaces() {
    try {
      const data = await apiRequest('/workspaces');
      state.workspaces = Array.isArray(data.workspaces) ? data.workspaces : [];
      renderWorkspaces();
    } catch (error) {
      if (error.status !== 401) showGlobalMessage(error.message, true);
    }
  }

  function openWorkspaceDrawer(tenantId) {
    const ws = state.workspaces.find(item => item.tenant_id === tenantId);
    if (!ws) return;
    state.editingTenantId = ws.tenant_id;

    const title = $('#sa-ws-dialog-title');
    const sub = $('#sa-ws-dialog-subtitle');
    const errEl = $('#sa-ws-dialog-error');
    if (title) title.textContent = ws.name || 'Управление организацией';
    if (sub) sub.textContent = ws.tenant_id;
    if (errEl) { errEl.hidden = true; errEl.textContent = ''; }

    const statusEl = $('#sa-edit-status');
    const stageEl = $('#sa-edit-pilot-stage');
    const aiLimitEl = $('#sa-edit-ai-limit');
    const budgetEl = $('#sa-edit-budget');
    const startEl = $('#sa-edit-pilot-start');
    const endEl = $('#sa-edit-pilot-end');
    const suspNote = $('#sa-edit-suspended-note');

    if (statusEl) statusEl.value = ws.status || 'active';
    if (stageEl) stageEl.value = ws.pilot_stage || 'active';
    if (aiLimitEl) aiLimitEl.value = String(ws.daily_ai_limit ?? 0);
    if (budgetEl) budgetEl.value = String(ws.monthly_budget_rub ?? 0);
    if (startEl) startEl.value = isoToDateTimeLocalUTC(ws.pilot_started_at);
    if (endEl) endEl.value = isoToDateTimeLocalUTC(ws.pilot_ends_at);
    if (suspNote) suspNote.hidden = (ws.status || 'active') !== 'suspended';

    const f30 = $('#sa-ws-fact-30d');
    const fTotal = $('#sa-ws-fact-total');
    const fUsers = $('#sa-ws-fact-users');
    const fAI = $('#sa-ws-fact-ai');
    if (f30) f30.textContent = formatNumber(ws.tickets_last_30d ?? ws.tickets_total ?? 0);
    if (fTotal) fTotal.textContent = formatNumber(ws.tickets_total ?? 0);
    if (fUsers) fUsers.textContent = formatNumber(ws.active_users ?? 0);
    if (fAI) fAI.textContent = formatNumber(ws.ai_calls_today ?? 0);

    const dialog = $('#sa-workspace-dialog');
    if (dialog) {
      if (typeof dialog.showModal === 'function') dialog.showModal();
      else dialog.open = true;
    }
  }

  async function saveWorkspace(event) {
    event.preventDefault();
    const tenantId = state.editingTenantId;
    if (!tenantId) return;
    const saveBtn = $('#sa-ws-dialog-save');
    const errEl = $('#sa-ws-dialog-error');
    if (saveBtn?.disabled) return;
    if (saveBtn) saveBtn.disabled = true;
    if (errEl) { errEl.hidden = true; errEl.textContent = ''; }

    const payload = {
      status: $('#sa-edit-status')?.value || 'active',
      pilot_stage: $('#sa-edit-pilot-stage')?.value || 'active',
      daily_ai_limit: Number.parseInt($('#sa-edit-ai-limit')?.value || '0', 10),
      monthly_budget_rub: Number.parseInt($('#sa-edit-budget')?.value || '0', 10),
      pilot_started_at: dateTimeLocalUTCToISO($('#sa-edit-pilot-start')?.value),
      pilot_ends_at: dateTimeLocalUTCToISO($('#sa-edit-pilot-end')?.value)
    };

    try {
      const data = await apiRequest(`/workspaces/${encodeURIComponent(tenantId)}`, {
        method: 'PATCH',
        body: payload
      });
      if (data.workspace) {
        const idx = state.workspaces.findIndex(w => w.tenant_id === tenantId);
        if (idx >= 0) state.workspaces[idx] = data.workspace;
        renderWorkspaces();
      }
      const dialog = $('#sa-workspace-dialog');
      if (dialog?.open && typeof dialog.close === 'function') dialog.close();
      showGlobalMessage(`Настройки организации ${tenantId} сохранены.`);
    } catch (error) {
      if (error.status !== 401 && errEl) {
        errEl.textContent = error.message;
        errEl.hidden = false;
      }
    } finally {
      if (saveBtn) saveBtn.disabled = false;
    }
  }

  /* ---- Tab 2: Provisioning Keys ---- */
  function keyLifecycleStatus(key) {
    if (key.used_at) return { text: 'Использован', tone: 'neutral', active: false };
    if (key.revoked_at) return { text: 'Отозван', tone: 'danger', active: false };
    if (key.expires_at && new Date(key.expires_at).getTime() <= Date.now()) {
      return { text: 'Истёк', tone: 'warn', active: false };
    }
    return { text: 'Активен', tone: 'ok', active: true };
  }

  function renderProvisioningKeys() {
    const tbody = $('#sa-keys-body');
    const count = $('#sa-keys-count');
    if (count) count.textContent = `Всего: ${state.keys.length}`;
    if (!tbody) return;
    if (!state.keys.length) {
      tbody.innerHTML = '<tr><td colspan="6" class="sa-empty">Ключи активации ещё не выпускались.</td></tr>';
      return;
    }
    tbody.innerHTML = state.keys.map(key => {
      const st = keyLifecycleStatus(key);
      const orgType = orgTypeLabels[key.organization_type] || key.organization_type || '';
      const stage = pilotStageLabels[key.pilot_stage]?.text || key.pilot_stage || '';
      const usedDetail = key.used_tenant_id ? `<span class="sa-cell-sub sa-mono">${escapeHTML(key.used_tenant_id)}</span>` : '';
      const actionCell = st.active
        ? `<button type="button" class="sa-button sa-button-danger sa-button-compact" data-revoke-key="${escapeHTML(key.id)}">Отозвать</button>`
        : '<span class="sa-muted">—</span>';
      return `<tr>
        <td class="sa-mono">${escapeHTML(key.key_prefix)}…</td>
        <td>
          <span class="sa-cell-primary">${escapeHTML(key.org_name_hint || 'Без названия')}</span>
          <span class="sa-cell-sub">${escapeHTML(orgType)}</span>
        </td>
        <td class="sa-tabular">
          <span class="sa-cell-primary">${escapeHTML(stage)}</span>
          <span class="sa-cell-sub">${escapeHTML(formatNumber(key.daily_ai_limit))} ИИ/день · ${escapeHTML(formatMoneyRub(key.monthly_budget_rub))}</span>
        </td>
        <td>${badgeMarkup(st.text, st.tone)}${usedDetail}</td>
        <td class="sa-tabular">${escapeHTML(formatDateTime(key.expires_at))}</td>
        <td class="sa-num">${actionCell}</td>
      </tr>`;
    }).join('');
  }

  async function loadProvisioningKeys() {
    try {
      const data = await apiRequest('/provisioning-keys');
      state.keys = Array.isArray(data.keys) ? data.keys : [];
      renderProvisioningKeys();
    } catch (error) {
      if (error.status !== 401) showGlobalMessage(error.message, true);
    }
  }

  async function createProvisioningKey(event) {
    event.preventDefault();
    const submitBtn = $('#sa-create-key-submit');
    if (submitBtn?.disabled) return;
    if (submitBtn) submitBtn.disabled = true;
    clearGlobalMessages();

    const payload = {
      org_name_hint: $('#sa-key-org-hint')?.value.trim() || '',
      organization_type: $('#sa-key-org-type')?.value || 'education',
      pilot_stage: $('#sa-key-pilot-stage')?.value || 'active',
      daily_ai_limit: Number.parseInt($('#sa-key-ai-limit')?.value || '200', 10),
      monthly_budget_rub: Number.parseInt($('#sa-key-budget')?.value || '0', 10),
      expires_in_hours: Number.parseInt($('#sa-key-expires-hours')?.value || '168', 10)
    };

    try {
      const data = await apiRequest('/provisioning-keys', {
        method: 'POST',
        body: payload
      });
      if (data.key) {
        state.keys.unshift(data.key);
        renderProvisioningKeys();
      }
      if (data.raw_key) {
        showRevealedKey(data.key, data.raw_key);
      }
      const hintInput = $('#sa-key-org-hint');
      if (hintInput) hintInput.value = '';
    } catch (error) {
      if (error.status !== 401) showGlobalMessage(error.message, true);
    } finally {
      if (submitBtn) submitBtn.disabled = false;
    }
  }

  async function revokeProvisioningKey(keyId, button) {
    if (!keyId || button?.disabled) return;
    if (button) button.disabled = true;
    clearGlobalMessages();
    try {
      const data = await apiRequest(`/provisioning-keys/${encodeURIComponent(keyId)}`, {
        method: 'DELETE'
      });
      if (data.key) {
        const idx = state.keys.findIndex(k => k.id === keyId);
        if (idx >= 0) state.keys[idx] = data.key;
        renderProvisioningKeys();
      }
      showGlobalMessage('Ключ активации отозван.');
    } catch (error) {
      if (error.status !== 401) showGlobalMessage(error.message, true);
    } finally {
      if (button) button.disabled = false;
    }
  }

  async function copyRevealedKey() {
    const status = $('#sa-copy-key-status');
    if (!revealedRawKey) return;
    try {
      if (navigator.clipboard?.writeText) {
        await navigator.clipboard.writeText(revealedRawKey);
      } else {
        const input = $('#sa-revealed-key');
        input?.select?.();
        document.execCommand?.('copy');
      }
      if (status) status.textContent = 'Ключ скопирован в буфер обмена.';
    } catch {
      if (status) status.textContent = 'Не удалось скопировать автоматически — выделите и скопируйте ключ вручную.';
    }
  }

  /* ---- Tab 3: Monitoring & Audit ---- */
  function setHealthBadge(el, text, tone) {
    if (!el) return;
    el.className = `sa-badge sa-badge-${tone}`;
    el.textContent = text;
  }

  function renderHealth() {
    const h = state.health;
    if (!h) return;
    const dbOk = h.database?.status === 'ok';
    setHealthBadge($('#sa-health-db-badge'), dbOk ? 'Доступна' : 'Недоступна', dbOk ? 'ok' : 'danger');
    const dbDetail = $('#sa-health-db-detail');
    if (dbDetail) dbDetail.textContent = dbOk ? `${formatNumber(h.database?.latency_ms ?? 0)} мс` : 'Ошибка подключения';

    const aiConfigured = Boolean(h.ai_provider?.configured);
    setHealthBadge($('#sa-health-ai-badge'), aiConfigured ? 'LLM активен' : 'Локальный режим', aiConfigured ? 'ok' : 'neutral');
    const aiDetail = $('#sa-health-ai-detail');
    const aiSub = $('#sa-health-ai-sub');
    if (aiDetail) aiDetail.textContent = h.ai_provider?.provider || 'Локальная эвристика';
    if (aiSub) aiSub.textContent = `Модель: ${h.ai_provider?.model || 'heuristic'} · режим: ${h.ai_provider?.mode || 'heuristic'}`;

    const q = h.ticket_deliveries || {};
    const failed = Number(q.failed) || 0;
    const pending = Number(q.pending) || 0;
    const qTone = failed > 0 ? 'danger' : (pending > 0 ? 'warn' : 'ok');
    const qText = failed > 0 ? `Ошибки: ${failed}` : (pending > 0 ? `В очереди: ${pending}` : 'Очередь пуста');
    setHealthBadge($('#sa-health-queue-badge'), qText, qTone);
    const setVal = (id, v) => { const el = $(id); if (el) el.textContent = formatNumber(v); };
    setVal('#sa-health-pending', pending);
    setVal('#sa-health-failed', failed);
    setVal('#sa-health-processing', q.processing || 0);
    setVal('#sa-health-sent24h', q.sent_last_24h || 0);

    const ch = h.channels || {};
    const chConnected = Number(ch.connected || 0);
    const chErrors = Number(ch.errors || 0);
    const chPaused = Number(ch.paused || 0);
    const chTotal = Number(ch.total_configured || 0);
    const chBadge = $('#sa-health-channels-badge');
    if (chBadge) {
      chBadge.className = `sa-badge ${chErrors > 0 ? 'sa-badge-danger' : chConnected > 0 ? 'sa-badge-ok' : 'sa-badge-neutral'}`;
      chBadge.textContent = chErrors > 0 ? `Ошибки: ${chErrors}` : chConnected > 0 ? 'Работают' : 'Нет активных';
    }
    setVal('#sa-health-ch-connected', chConnected);
    setVal('#sa-health-ch-errors', chErrors);
    setVal('#sa-health-ch-paused', chPaused);
    setVal('#sa-health-ch-total', chTotal);
    const chErrEl = $('#sa-health-ch-last-error');
    if (chErrEl) {
      const recent = Array.isArray(ch.recent_errors) ? ch.recent_errors : [];
      if (recent.length > 0) {
        const first = recent[0];
        chErrEl.textContent = `${first.tenant_id} (${first.channel_type}): ${first.last_error}`;
      } else {
        chErrEl.textContent = 'Ошибок подключения каналов не зафиксировано.';
      }
    }
  }

  function formatAuditDetails(details) {
    if (!details || typeof details !== 'object') return '—';
    const parts = Object.entries(details)
      .filter(([, v]) => v !== undefined && v !== null && v !== '')
      .map(([k, v]) => `${k}: ${typeof v === 'object' ? JSON.stringify(v) : String(v)}`);
    return parts.length ? parts.join(' · ') : '—';
  }

  function renderAudit() {
    const tbody = $('#sa-audit-body');
    const count = $('#sa-audit-count');
    if (count) count.textContent = `Записей: ${state.audit.length}`;
    if (!tbody) return;
    if (!state.audit.length) {
      tbody.innerHTML = '<tr><td colspan="6" class="sa-empty">Записей аудита пока нет.</td></tr>';
      return;
    }
    tbody.innerHTML = state.audit.map(entry => {
      const label = auditEventLabels[entry.event_type] || entry.event_type;
      const target = entry.target_id ? `${entry.target_type ? `${entry.target_type}: ` : ''}${entry.target_id}` : '—';
      return `<tr>
        <td class="sa-tabular">${escapeHTML(formatDateTime(entry.created_at))}</td>
        <td>
          <span class="sa-cell-primary">${escapeHTML(label)}</span>
          <span class="sa-cell-sub sa-mono">${escapeHTML(entry.event_type)}</span>
        </td>
        <td>${escapeHTML(entry.admin_email || entry.admin_id || 'system')}</td>
        <td class="sa-mono">${escapeHTML(target)}</td>
        <td class="sa-mono">${escapeHTML(entry.ip || '—')}</td>
        <td><span class="sa-cell-sub">${escapeHTML(formatAuditDetails(entry.details))}</span></td>
      </tr>`;
    }).join('');
  }

  async function loadMonitoring() {
    try {
      const [healthData, auditData] = await Promise.all([
        apiRequest('/health'),
        apiRequest('/audit?limit=50')
      ]);
      state.health = healthData;
      state.audit = Array.isArray(auditData.entries) ? auditData.entries : [];
      renderHealth();
      renderAudit();
    } catch (error) {
      if (error.status !== 401) showGlobalMessage(error.message, true);
    }
  }

  /* ---- Auth Flow ---- */
  async function submitLogin(event) {
    event.preventDefault();
    const submitBtn = $('#sa-login-submit');
    if (submitBtn?.disabled) return;
    showLoginError('');

    const emailEl = $('#sa-email');
    const passEl = $('#sa-password');
    const totpEl = $('#sa-totp');
    const email = emailEl?.value.trim() || '';
    const password = passEl?.value || '';
    const totpCode = (totpEl?.value || '').replace(/\s+/g, '');

    if (!email || !password) {
      showLoginError('Укажите почту и пароль суперадминистратора.');
      (!email ? emailEl : passEl)?.focus?.();
      return;
    }
    if (!/^\d{6}$/.test(totpCode)) {
      if (totpEl) totpEl.setAttribute('aria-invalid', 'true');
      showLoginError('Введите корректный 6-значный код TOTP.');
      totpEl?.focus?.();
      return;
    }
    if (totpEl) totpEl.removeAttribute('aria-invalid');

    if (submitBtn) submitBtn.disabled = true;
    try {
      const data = await apiRequest('/login', {
        method: 'POST',
        body: { email, password, totp_code: totpCode }
      });
      state.csrfToken = data.csrf_token || '';
      if (passEl) passEl.value = '';
      if (totpEl) totpEl.value = '';
      setAuthenticatedUI(data.admin);
      switchTab('workspaces');
    } catch (error) {
      if (error.status === 429) {
        showLoginError(error.message || 'Слишком много попыток входа. Повторите через минуту.');
      } else if (error.status === 401) {
        showLoginError(error.message || 'Неверная почта, пароль или код 2FA.');
      } else {
        showLoginError(error.message || 'Не удалось выполнить вход.');
      }
      if (totpEl) {
        totpEl.value = '';
        totpEl.focus?.();
      }
    } finally {
      if (submitBtn) submitBtn.disabled = false;
    }
  }

  async function logout() {
    clearRevealedKey();
    try {
      await apiRequest('/logout', { method: 'POST' });
    } catch {
      // Clear UI state even if session was already expired.
    }
    setAuthenticatedUI(null);
    showLoginError('');
    $('#sa-email')?.focus?.();
  }

  async function restoreSession() {
    try {
      const data = await apiRequest('/me');
      if (data?.admin) {
        setAuthenticatedUI(data.admin);
        switchTab(state.activeTab || 'workspaces');
        return true;
      }
    } catch {
      // Unauthenticated: remain on login gate without showing a scary error.
    }
    setAuthenticatedUI(null);
    showLoginError('');
    return false;
  }

  function installDialogLightDismissFallback() {
    if (typeof HTMLDialogElement === 'undefined' || 'closedBy' in HTMLDialogElement.prototype) return;
    const isOutside = (e, dialog) => {
      const r = dialog.getBoundingClientRect();
      return e.clientX < r.left || e.clientX > r.right || e.clientY < r.top || e.clientY > r.bottom;
    };
    $$('dialog[closedby="any"]').forEach(dialog => {
      let pressedOutside = false;
      dialog.addEventListener('pointerdown', e => { pressedOutside = isOutside(e, dialog); });
      dialog.addEventListener('pointerup', e => {
        if (pressedOutside && isOutside(e, dialog) && typeof dialog.close === 'function') dialog.close();
      });
    });
  }

  function bindEvents() {
    $('#sa-login-form')?.addEventListener('submit', submitLogin);
    $('#sa-toggle-password')?.addEventListener('click', event => {
      const btn = event.currentTarget;
      const input = $('#sa-password');
      if (!input) return;
      const showing = input.type === 'text';
      input.type = showing ? 'password' : 'text';
      btn.setAttribute('aria-pressed', String(!showing));
      btn.textContent = showing ? 'Показать' : 'Скрыть';
    });
    $('#sa-totp')?.addEventListener('input', event => {
      event.currentTarget.removeAttribute('aria-invalid');
    });

    $('#sa-theme-toggle')?.addEventListener('click', toggleTheme);
    $('#sa-login-theme-toggle')?.addEventListener('click', toggleTheme);
    $('#sa-logout-button')?.addEventListener('click', logout);

    $('#sa-mobile-nav-toggle')?.addEventListener('click', () => {
      const shell = $('#sa-main');
      const toggle = $('#sa-mobile-nav-toggle');
      if (!shell || !toggle) return;
      const open = shell.classList.toggle('nav-open');
      toggle.setAttribute('aria-expanded', String(open));
      if (open) $('.sa-tab[aria-current="page"]')?.focus?.();
    });

    document.addEventListener('keydown', event => {
      if (event.key === 'Escape' && $('#sa-main')?.classList?.contains('nav-open')) {
        closeMobileNav(true);
        event.preventDefault();
      }
    });

    $('#sa-nav')?.addEventListener('click', event => {
      const btn = event.target?.closest?.('[data-sa-tab]');
      if (!btn) return;
      switchTab(btn.dataset.saTab);
      if (window.innerWidth <= 900) {
        $(`#sa-view-${btn.dataset.saTab} h1`)?.focus?.({ preventScroll: true });
      }
    });

    $('#sa-refresh-workspaces')?.addEventListener('click', loadWorkspaces);
    $('#sa-refresh-keys')?.addEventListener('click', loadProvisioningKeys);
    $('#sa-refresh-monitoring')?.addEventListener('click', loadMonitoring);

    $('#sa-workspaces-body')?.addEventListener('click', event => {
      const editBtn = event.target?.closest?.('[data-edit-workspace]');
      if (editBtn) {
        openWorkspaceDrawer(editBtn.dataset.editWorkspace);
        return;
      }
      const row = event.target?.closest?.('tr[data-tenant-id]');
      if (row) openWorkspaceDrawer(row.dataset.tenantId);
    });

    $('#sa-edit-status')?.addEventListener('change', event => {
      const note = $('#sa-edit-suspended-note');
      if (note) note.hidden = event.currentTarget.value !== 'suspended';
    });

    $('#sa-workspace-form')?.addEventListener('submit', saveWorkspace);
    const closeWsDialog = () => {
      const dialog = $('#sa-workspace-dialog');
      if (dialog?.open && typeof dialog.close === 'function') dialog.close();
    };
    $('#sa-ws-dialog-close')?.addEventListener('click', closeWsDialog);
    $('#sa-ws-dialog-cancel')?.addEventListener('click', closeWsDialog);

    $('#sa-create-key-form')?.addEventListener('submit', createProvisioningKey);
    $('#sa-keys-body')?.addEventListener('click', event => {
      const revokeBtn = event.target?.closest?.('[data-revoke-key]');
      if (!revokeBtn) return;
      revokeProvisioningKey(revokeBtn.dataset.revokeKey, revokeBtn);
    });

    $('#sa-copy-key-button')?.addEventListener('click', copyRevealedKey);
    $('#sa-key-dialog-close')?.addEventListener('click', clearRevealedKey);
    $('#sa-key-dialog')?.addEventListener('close', () => {
      const dialog = $('#sa-key-dialog');
      if (dialog) dialog.returnValue = '';
      clearRevealedKey();
    });

    window.addEventListener('pagehide', clearRevealedKey);
    window.addEventListener('beforeunload', clearRevealedKey);
    installDialogLightDismissFallback();
  }

  function init() {
    applyTheme(document.documentElement.dataset.theme === 'dark' ? 'dark' : 'light');
    bindEvents();
    restoreSession();
  }

  // Exported for deterministic unit/UI testing in tests/ui-platform-admin.test.cjs.
  window.FlowOpsPlatformAdmin = {
    init,
    restoreSession,
    submitLogin,
    logout,
    switchTab,
    loadWorkspaces,
    openWorkspaceDrawer,
    saveWorkspace,
    loadProvisioningKeys,
    createProvisioningKey,
    revokeProvisioningKey,
    loadMonitoring,
    showRevealedKey,
    clearRevealedKey,
    copyRevealedKey,
    currentCSRFToken,
    hasRevealedKey: () => Boolean(revealedRawKey),
    getState: () => ({ ...state })
  };

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', init);
  } else {
    init();
  }
})();
