/* Progressive-enhancement hackathon UI modules: AI Trace & PII Shield,
   Demo Role Switcher, Visual SVG Workflow DAG & Process Mining Map,
   Interactive Pilot Scaling Calculator, and 1C Ticket Context card. */
(() => {
  'use strict';

  const $ = (selector, root = document) => (root && root.querySelector ? root.querySelector(selector) : null);
  const api = () => window.FlowOpsSupport;
  const esc = value =>
    String(value ?? '').replace(/[&<>"']/g, char => ({
      '&': '&amp;',
      '<': '&lt;',
      '>': '&gt;',
      '"': '&quot;',
      "'": '&#39;'
    }[char]));

  let svgCounter = 0;

  const fallbackDepartments = {
    Unassigned: 'Не назначен',
    General: 'Общее',
    IT: 'ДЦТ (IT)',
    HR: 'УКО (HR)',
    Accounting: 'УБУиО (Бухгалтерия)',
    Facilities: 'АХО',
    Academic: 'Учебный офис',
    Records: 'Документооборот',
    Approvals: 'Согласования',
    Billing: 'Финансы и биллинг'
  };

  function departmentLabel(code, { short = false } = {}) {
    const key = String(code ?? '').trim();
    if (!key) return 'Общее';
    const helper = api()?.departmentLabel;
    if (typeof helper === 'function') return helper(key, { short });
    const orgMap = api()?.departments?.();
    const orgDesc = orgMap && orgMap[key];
    const fallback = fallbackDepartments[key];
    if (short) {
      if (orgDesc && orgDesc.length <= 24) return orgDesc;
      return fallback || orgDesc || key;
    }
    return orgDesc || fallback || key;
  }

  /* ----------------------------------------------------------------------
   * 1. AI Decision Trace & PII Shield panel
   * -------------------------------------------------------------------- */
  const piiTypeLabels = {
    PERSON: 'ФИО',
    PHONE: 'Телефон',
    EMAIL: 'Email',
    INN: 'ИНН',
    SNILS: 'СНИЛС',
    PASSPORT: 'Паспорт',
    CARD: 'Карта',
    ADDRESS: 'Адрес',
    ACCOUNT: 'Счёт',
    STUDENT_ID: 'Студ. билет'
  };

  function highlightMaskedTokens(text) {
    return esc(text).replace(/\[([A-Z][A-Z0-9_]*_\d+)\]/g, '<mark class="pii-token">[$1]</mark>');
  }

  function renderAITrace(ticket, { open = false } = {}) {
    const trace = ticket?.ai_trace;
    if (!trace || typeof trace !== 'object') return '';

    const piiCount = Math.max(0, Number(trace.pii_masked_count) || 0);
    const piiTypes = Array.isArray(trace.pii_masked_types) ? trace.pii_masked_types.filter(Boolean) : [];
    const loggingDisabled = trace.data_logging_disabled !== false;
    const isHeuristic = String(trace.model || '').trim().toLowerCase() === 'heuristic';
    const isGroundedAI = trace.grounded_mode === true && !isHeuristic;
    const isFallback = !isGroundedAI && (isHeuristic || trace.grounded_mode === false);
    const latency = Number(trace.latency_ms);
    const latencyLabel = Number.isFinite(latency) && latency > 0
      ? (latency >= 1000 ? `${(latency / 1000).toFixed(2)} с` : `${Math.round(latency)} мс`)
      : '';

    const steps = Array.isArray(trace.regulation_steps) ? trace.regulation_steps : [];
    const primarySteps = steps.filter(step => step && (step.selected || step.skipped_reason));
    const otherSteps = steps.filter(step => step && !step.selected && !step.skipped_reason);

    const renderStepItem = step => {
      if (step.selected) {
        const pillText = isGroundedAI ? 'выбрано ИИ → склеено сервером дословно' : 'Локальный регламент';
        const pillClass = isGroundedAI ? 'ai-step-pill ai-step-pill-selected' : 'ai-step-pill ai-step-pill-fallback';
        return `<li class="ai-step ai-step-selected"><div class="ai-step-head"><span class="${pillClass}">${pillText}</span>${step.id ? `<code class="ai-step-id">${esc(step.id)}</code>` : ''}</div><p>${esc(step.text || '')}</p></li>`;
      }
      if (step.skipped_reason) {
        const reason = step.skipped_reason === 'already_tried'
          ? 'пропущен: уже проверено сотрудником'
          : `пропущен: ${step.skipped_reason}`;
        return `<li class="ai-step ai-step-skipped"><div class="ai-step-head"><span class="ai-step-pill ai-step-pill-skipped">${esc(reason)}</span>${step.id ? `<code class="ai-step-id">${esc(step.id)}</code>` : ''}</div><p>${esc(step.text || '')}</p></li>`;
      }
      return `<li class="ai-step ai-step-muted">${step.id ? `<code class="ai-step-id">${esc(step.id)}</code> ` : ''}<span>${esc(step.text || '')}</span></li>`;
    };

    const piiBanner = `Замаскировано ПДн: ${piiCount} · 0 ПДн передано в облако${loggingDisabled ? ' · x-data-logging-enabled: false' : ''}`;
    const piiChips = piiTypes.length
      ? `<div class="ai-trace-chips">${piiTypes.map(type => `<span class="ai-pii-chip" title="${esc(piiTypeLabels[type] || type)}">${esc(type)}</span>`).join('')}</div>`
      : '';
    const maskedPreview = trace.masked_input_preview
      ? `<div class="ai-masked-preview"><small>Текст, отправленный в модель после маскирования:</small><p>${highlightMaskedTokens(trace.masked_input_preview)}</p></div>`
      : '';

    const evidenceBadge = isGroundedAI
      ? '<span class="ai-grounded-badge">0% галлюцинаций · дословная склейка</span>'
      : isFallback
        ? '<span class="ai-grounded-badge ai-fallback-badge">Резервный режим (полный текст регламента)</span>'
        : '';

    const evidenceBlock = (steps.length || isGroundedAI || isFallback)
      ? `<section class="ai-trace-block">
          <div class="ai-trace-block-head"><h4>Доказательная база регламента</h4>${evidenceBadge}</div>
          ${trace.source_title ? `<p class="ai-trace-source">Источник: <strong>${esc(trace.source_title)}</strong></p>` : ''}
          ${primarySteps.length ? `<ol class="ai-steps-list">${primarySteps.map(renderStepItem).join('')}</ol>` : ''}
          ${otherSteps.length ? `<details class="ai-steps-other"><summary>Остальные пункты регламента (${otherSteps.length})</summary><ol class="ai-steps-list">${otherSteps.map(renderStepItem).join('')}</ol></details>` : ''}
        </section>`
      : '';

    const auditItems = [
      trace.provider ? ['Провайдер', trace.provider] : null,
      trace.model ? ['Модель', trace.model] : null,
      latencyLabel ? ['Время ответа', latencyLabel] : null,
      trace.source_title ? ['Регламент', trace.source_title] : null,
      ['Логирование у провайдера', loggingDisabled ? 'Отключено (x-data-logging-enabled: false)' : 'По умолчанию']
    ].filter(Boolean);

    const summaryBadges = [
      `<span class="ai-summary-chip ai-summary-shield">ПДн: ${piiCount}</span>`,
      isGroundedAI
        ? '<span class="ai-summary-chip ai-summary-grounded">0% галлюцинаций</span>'
        : isFallback
          ? '<span class="ai-summary-chip ai-summary-fallback">Локальный регламент</span>'
          : '',
      latencyLabel ? `<span class="ai-summary-chip">${esc(latencyLabel)}</span>` : ''
    ].filter(Boolean).join('');

    return `<details class="ai-trace-card" ${open ? 'open' : ''}>
      <summary class="ai-trace-summary">
        <span class="ai-trace-title">
          <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10Z"/><path d="m9 12 2 2 4-4"/></svg>
          <span>Прозрачность ИИ и PII Shield</span>
        </span>
        <span class="ai-trace-summary-chips">${summaryBadges}</span>
      </summary>
      <div class="ai-trace-body">
        <section class="ai-trace-block ai-trace-shield">
          <h4>PII Shield · 152-ФЗ</h4>
          <div class="ai-shield-banner">${esc(piiBanner)}</div>
          ${piiChips}
          ${maskedPreview}
        </section>
        ${evidenceBlock}
        <section class="ai-trace-block ai-trace-audit">
          <h4>Модель и аудит</h4>
          <dl class="ai-audit-grid">${auditItems.map(([label, value]) => `<div><dt>${esc(label)}</dt><dd>${esc(value)}</dd></div>`).join('')}</dl>
        </section>
      </div>
    </details>`;
  }

  function attachAITrace(container, ticket, options = {}) {
    if (!container || !ticket?.ai_trace || api()?.role?.() === 'employee') return null;
    container.querySelector('.ai-trace-card')?.remove();
    const html = renderAITrace(ticket, options);
    if (!html) return null;
    const tpl = document.createElement('template');
    tpl.innerHTML = html;
    const node = tpl.content.firstElementChild;
    const anchor = container.querySelector('.ticket-meta') || container.querySelector('.routing-details');
    if (anchor) anchor.after(node);
    else container.append(node);
    return node;
  }

  /* ----------------------------------------------------------------------
   * 2. 1-Click Demo Role Switcher
   * -------------------------------------------------------------------- */
  const roleShortNames = {
    employee: 'Студент',
    operator: 'Оператор',
    analyst: 'Аналитик',
    admin: 'Админ'
  };

  let demoConfig = null;
  let demoSwitching = false;
  let demoListenersBound = false;

  function demoAccountLabel(account) {
    return account.label || roleShortNames[account.role] || account.name || account.email;
  }

  function renderDemoAuthPanel() {
    const panel = $('#demo-auth-panel');
    if (!panel) return;
    if (!demoConfig?.accounts?.length) {
      panel.hidden = true;
      panel.replaceChildren();
      return;
    }
    const workspace = demoConfig.workspaceName || 'Финансовый университет';
    panel.innerHTML = `<div class="demo-auth-head"><strong>Быстрый вход в демо: ${esc(workspace)}</strong><small>Переключение персоны в 1 клик без ввода пароля</small></div><div class="demo-auth-buttons">${demoConfig.accounts.map(account => `<button type="button" class="demo-auth-btn" data-demo-email="${esc(account.email)}" data-demo-label="${esc(demoAccountLabel(account))}"><b>${esc(demoAccountLabel(account))}</b><span>${esc(account.name || account.email)}</span></button>`).join('')}</div>`;
    panel.hidden = false;
    if (!demoSwitching) {
      panel.querySelectorAll('[data-demo-email]').forEach(button => { button.disabled = false; });
    }
  }

  function syncDemoSwitcher(user = api()?.currentUser?.()) {
    const bar = $('#demo-role-switcher');
    if (!user) {
      demoSwitching = false;
      document.querySelectorAll('[data-demo-email]').forEach(button => { button.disabled = false; });
    }
    if (!bar) return;
    if (!demoConfig?.accounts?.length || !user) {
      bar.hidden = true;
      bar.replaceChildren();
      return;
    }
    const activeEmail = String(user.email || '').toLowerCase();
    bar.innerHTML = `<span class="demo-switcher-tag">Демо</span>${demoConfig.accounts.map(account => {
      const isCurrent = activeEmail && String(account.email || '').toLowerCase() === activeEmail;
      return `<button type="button" class="demo-role-pill${isCurrent ? ' active' : ''}" data-demo-email="${esc(account.email)}" data-demo-label="${esc(demoAccountLabel(account))}" aria-pressed="${isCurrent ? 'true' : 'false'}" title="${esc(account.name ? `${account.name} (${account.email})` : account.email)}">${esc(demoAccountLabel(account))}</button>`;
    }).join('')}`;
    bar.hidden = false;
    if (!demoSwitching) {
      bar.querySelectorAll('[data-demo-email]').forEach(button => { button.disabled = false; });
    }
  }

  async function switchDemoAccount(email, label = '') {
    if (!email || demoSwitching) return false;
    demoSwitching = true;
    const buttons = [...document.querySelectorAll('[data-demo-email]')];
    buttons.forEach(button => { button.disabled = true; });
    try {
      const csrf = api()?.csrfToken?.() || '';
      const response = await fetch('/api/v1/demo/switch', {
        method: 'POST',
        credentials: 'same-origin',
        headers: {
          'Content-Type': 'application/json',
          ...(csrf ? { 'X-CSRF-Token': csrf } : {})
        },
        body: JSON.stringify({ email })
      });
      const result = await response.json().catch(() => ({}));
      if (!response.ok) throw new Error(result.error || 'Не удалось переключить демо-роль');
      if (api()?.switchDemoSession) {
        await api().switchDemoSession(result.user || null);
      }
      demoSwitching = false;
      syncDemoSwitcher(result.user || api()?.currentUser?.());
      api()?.notify?.(`Вы вошли как ${label || result.user?.display_name || email}`);
      return true;
    } catch (error) {
      api()?.notify?.(error.message || 'Ошибка переключения роли');
      return false;
    } finally {
      demoSwitching = false;
      buttons.forEach(button => { button.disabled = false; });
      document.querySelectorAll('[data-demo-email]').forEach(button => { button.disabled = false; });
    }
  }

  function bindDemoSwitchListeners() {
    if (demoListenersBound) return;
    demoListenersBound = true;
    for (const id of ['#demo-auth-panel', '#demo-role-switcher']) {
      const el = $(id);
      if (!el) continue;
      el.addEventListener('click', event => {
        const button = event.target.closest('[data-demo-email]');
        if (!button || button.disabled) return;
        switchDemoAccount(button.dataset.demoEmail, button.dataset.demoLabel);
      });
    }
  }

  async function loadDemoAccounts() {
    bindDemoSwitchListeners();
    try {
      const response = await fetch('/api/v1/demo/accounts', {
        credentials: 'same-origin',
        cache: 'no-store'
      });
      if (!response.ok) return null;
      const data = await response.json().catch(() => null);
      if (data && typeof data.open_workspace_signup === 'boolean') {
        api()?.applyWorkspaceSignupPolicy?.(data.open_workspace_signup);
      }
      if (!data || data.enabled !== true || !Array.isArray(data.accounts) || !data.accounts.length) {
        demoConfig = null;
        renderDemoAuthPanel();
        syncDemoSwitcher(null);
        return null;
      }
      demoConfig = {
        workspaceName: data.workspace_name || data.organization || 'Финансовый университет',
        accounts: data.accounts
      };
      renderDemoAuthPanel();
      syncDemoSwitcher(api()?.currentUser?.());
      return demoConfig;
    } catch {
      return null;
    }
  }

  /* ----------------------------------------------------------------------
   * 3A. Visual SVG Workflow DAG
   * -------------------------------------------------------------------- */
  const workflowKindLabels = {
    start: 'Начало',
    condition: 'Условие',
    collect: 'Сбор данных',
    check: 'Проверка',
    assign: 'Назначение',
    task: 'Задача',
    transfer: 'Передача',
    approve: 'Согласование',
    notify: 'Уведомление',
    wait: 'Ожидание',
    http: 'API-вызов',
    end: 'Завершение'
  };

  const workflowStateLabels = {
    done: 'Выполнен',
    completed: 'Выполнен',
    waiting: 'Ожидает действия',
    running: 'Выполняется',
    open: 'Активен',
    pending: 'Ожидает',
    skipped: 'Пропущен',
    failed: 'Ошибка',
    rejected: 'Отклонён',
    timed_out: 'Истёк срок',
    cancelled: 'Отменён'
  };

  function workflowStateBucket(state) {
    if (['done', 'completed'].includes(state)) return 'done';
    if (['waiting', 'running', 'open'].includes(state)) return 'active';
    if (['failed', 'rejected', 'timed_out', 'cancelled'].includes(state)) return 'failed';
    return 'pending';
  }

  function truncateLabel(text, max = 21) {
    const str = String(text || '').trim();
    return str.length > max ? `${str.slice(0, max - 1)}…` : str;
  }

  function wrapLabel(text, maxChars = 22, maxLines = 2) {
    const words = String(text || '').trim().split(/\s+/).filter(Boolean);
    if (!words.length) return [''];
    const lines = [];
    let current = '';
    for (let i = 0; i < words.length; i++) {
      const word = words[i];
      const candidate = current ? `${current} ${word}` : word;
      if (candidate.length <= maxChars) {
        current = candidate;
      } else if (!current) {
        if (lines.length === maxLines - 1) {
          lines.push(truncateLabel(word, maxChars));
          current = '';
          break;
        }
        lines.push(word.slice(0, maxChars));
        current = word.slice(maxChars);
      } else if (lines.length === maxLines - 1) {
        const rest = [current, ...words.slice(i)].join(' ');
        lines.push(truncateLabel(rest, maxChars));
        current = '';
        break;
      } else {
        lines.push(current);
        current = word;
      }
    }
    if (current && lines.length < maxLines) {
      lines.push(truncateLabel(current, maxChars));
    }
    return lines.length ? lines : [''];
  }

  function renderWorkflowDAG(nodes, stepStates = null) {
    const list = Array.isArray(nodes) ? nodes.filter(n => n && n.id) : [];
    if (!list.length) return '';

    const byId = new Map();
    list.forEach(node => { byId.set(node.id, node); });

    const layers = new Map();
    const visiting = new Set();
    const computeLayer = id => {
      if (layers.has(id)) return layers.get(id);
      if (visiting.has(id)) return 0;
      visiting.add(id);
      const node = byId.get(id);
      const preds = (Array.isArray(node?.after) ? node.after : []).filter(pred => byId.has(pred) && pred !== id);
      let depth = 0;
      for (const pred of preds) {
        depth = Math.max(depth, computeLayer(pred) + 1);
      }
      visiting.delete(id);
      layers.set(id, depth);
      return depth;
    };
    list.forEach(node => computeLayer(node.id));

    const columns = [];
    for (const node of list) {
      const col = layers.get(node.id) || 0;
      if (!columns[col]) columns[col] = [];
      columns[col].push(node);
    }
    const compactCols = columns.filter(col => Array.isArray(col) && col.length);
    const orderedNodes = compactCols.flat();

    const nodeW = 196;
    const nodeH = 70;
    const colGap = 48;
    const rowGap = 18;
    const padX = 24;
    const padY = 20;
    const maxRows = Math.max(1, ...compactCols.map(col => col.length));
    const totalH = padY * 2 + maxRows * nodeH + Math.max(0, maxRows - 1) * rowGap;
    const totalW = padX * 2 + compactCols.length * nodeW + Math.max(0, compactCols.length - 1) * colGap;

    const coords = new Map();
    compactCols.forEach((colNodes, colIndex) => {
      const colH = colNodes.length * nodeH + Math.max(0, colNodes.length - 1) * rowGap;
      const offsetY = (totalH - colH) / 2;
      colNodes.forEach((node, rowIndex) => {
        coords.set(node.id, {
          x: padX + colIndex * (nodeW + colGap),
          y: offsetY + rowIndex * (nodeH + rowGap)
        });
      });
    });

    const markerId = `wf-arrow-${++svgCounter}`;
    const stateLookup = id => {
      if (!stepStates) return null;
      return typeof stepStates.get === 'function' ? stepStates.get(id) : stepStates[id];
    };

    const edgesSVG = [];
    for (const node of orderedNodes) {
      const dst = coords.get(node.id);
      if (!dst) continue;
      const preds = (Array.isArray(node.after) ? node.after : []).filter(pred => coords.has(pred) && pred !== node.id);
      for (const predId of preds) {
        const src = coords.get(predId);
        const x1 = src.x + nodeW;
        const y1 = src.y + nodeH / 2;
        const x2 = dst.x;
        const y2 = dst.y + nodeH / 2;
        const dx = Math.max(22, Math.abs(x2 - x1) * 0.45);
        const d = `M ${x1} ${y1} C ${x1 + dx} ${y1}, ${x2 - dx} ${y2}, ${x2 - 2} ${y2}`;
        const predState = stateLookup(predId);
        const edgeClass = predState ? `dag-edge dag-edge-${workflowStateBucket(predState.state)}` : 'dag-edge';
        edgesSVG.push(`<path class="${edgeClass}" d="${d}" fill="none" marker-end="url(#${markerId})" />`);
      }
    }

    const nodesSVG = orderedNodes.map(node => {
      const pos = coords.get(node.id);
      const stepInfo = stateLookup(node.id);
      const bucket = stepInfo ? workflowStateBucket(stepInfo.state) : (node.kind === 'start' || node.kind === 'end' ? 'terminal' : 'design');
      const titleText = node.title || workflowKindLabels[node.kind] || node.id;
      const titleLines = wrapLabel(titleText, 22, 2);
      const subText = stepInfo
        ? `${workflowStateLabels[stepInfo.state] || stepInfo.state}${stepInfo.error ? ' · ошибка' : ''}`
        : `${workflowKindLabels[node.kind] || node.kind || 'Шаг'} · ${node.id}`;
      const tooltip = `${titleText} (${node.id})${stepInfo ? ` — ${workflowStateLabels[stepInfo.state] || stepInfo.state}${stepInfo.error ? ': ' + stepInfo.error : ''}` : ''}`;
      const titleMarkup = titleLines.length > 1
        ? `<text class="dag-node-title" x="15" y="23">${esc(titleLines[0])}</text><text class="dag-node-title" x="15" y="38">${esc(titleLines[1])}</text>`
        : `<text class="dag-node-title" x="15" y="28">${esc(titleLines[0])}</text>`;
      const subY = titleLines.length > 1 ? 56 : 50;
      return `<g class="dag-node dag-node-${bucket}" transform="translate(${pos.x},${pos.y})">
        <title>${esc(tooltip)}</title>
        <rect class="dag-node-box" width="${nodeW}" height="${nodeH}" rx="10" ry="10" />
        <rect class="dag-node-accent" width="5" height="${nodeH}" rx="3" ry="3" />
        ${titleMarkup}
        <text class="dag-node-sub" x="15" y="${subY}">${esc(truncateLabel(subText, 27))}</text>
      </g>`;
    }).join('');

    const legend = stepStates
      ? `<div class="dag-legend" aria-hidden="true"><span><i class="dag-dot dag-dot-done"></i>Выполнен</span><span><i class="dag-dot dag-dot-active"></i>В работе / ожидание</span><span><i class="dag-dot dag-dot-pending"></i>Ожидает</span><span><i class="dag-dot dag-dot-failed"></i>Ошибка</span></div>`
      : `<div class="dag-legend" aria-hidden="true"><span>Параллельные ветви показаны в одном столбце · шагов: ${orderedNodes.length}</span></div>`;

    return `<div class="dag-wrap">
      <div class="dag-scroll workflow-dag-scroll">
        <svg class="dag-svg" viewBox="0 0 ${totalW} ${totalH}" width="${totalW}" height="${totalH}" style="width:100%;height:auto;max-width:${totalW}px;display:block" role="img" aria-label="Схема бизнес-процесса из ${orderedNodes.length} шагов">
          <defs>
            <marker id="${markerId}" viewBox="0 0 10 10" refX="8" refY="5" markerWidth="6" markerHeight="6" orient="auto-start-reverse">
              <path d="M 0 1 L 10 5 L 0 9 z" class="dag-arrow-head" />
            </marker>
          </defs>
          <g class="dag-edges">${edgesSVG.join('')}</g>
          <g class="dag-nodes">${nodesSVG}</g>
        </svg>
      </div>
      ${legend}
    </div>`;
  }

  /* ----------------------------------------------------------------------
   * 3B. Visual SVG Process Mining Route Map
   * -------------------------------------------------------------------- */
  function renderProcessRouteMap(routes) {
    const list = Array.isArray(routes) ? routes.filter(r => r && typeof r.path === 'string' && r.path.trim()) : [];
    if (!list.length) return '';

    const nodeStats = new Map();
    const edgeStats = new Map();

    const ensureNode = name => {
      if (!nodeStats.has(name)) {
        nodeStats.set(name, {
          name,
          total: 0,
          startTickets: 0,
          firstPosSum: 0,
          firstPosWeight: 0,
          hasLoop: false,
          hasEdge: false
        });
      }
      return nodeStats.get(name);
    };

    for (const route of list) {
      const weight = Math.max(1, Number(route.tickets) || 1);
      const parts = route.path.split(' → ').map(s => s.trim()).filter(Boolean);
      const seenInRoute = new Set();
      parts.forEach((name, idx) => {
        const info = ensureNode(name);
        if (!seenInRoute.has(name)) {
          info.total += weight;
          info.firstPosSum += idx * weight;
          info.firstPosWeight += weight;
          if (idx === 0) info.startTickets += weight;
        }
        if (idx > 0) {
          const from = parts[idx - 1];
          const to = name;
          const isBackEdge = seenInRoute.has(to) || from === to;
          const key = `${from}\u0000${to}`;
          if (!edgeStats.has(key)) edgeStats.set(key, { from, to, count: 0, loopCount: 0 });
          const edge = edgeStats.get(key);
          edge.count += weight;
          ensureNode(from).hasEdge = true;
          ensureNode(to).hasEdge = true;
          if (isBackEdge) {
            edge.loopCount += weight;
            ensureNode(to).hasLoop = true;
            ensureNode(from).hasLoop = true;
          }
        }
        seenInRoute.add(name);
      });
    }

    // Topological rank ordering: connected nodes first, then weighted first appearance (start nodes leftmost), then start volume.
    const nodesSorted = [...nodeStats.values()].sort((a, b) => {
      if (a.hasEdge !== b.hasEdge) return a.hasEdge ? -1 : 1;
      const avgA = a.firstPosSum / Math.max(1, a.firstPosWeight);
      const avgB = b.firstPosSum / Math.max(1, b.firstPosWeight);
      if (Math.abs(avgA - avgB) > 1e-6) return avgA - avgB;
      if (b.startTickets !== a.startTickets) return b.startTickets - a.startTickets;
      if (b.total !== a.total) return b.total - a.total;
      return a.name.localeCompare(b.name);
    });

    const nodeW = 166;
    const nodeH = 56;
    const colGap = 58;
    const padX = 24;
    const topArcSpace = 62;
    const bottomArcSpace = 58;
    const totalW = padX * 2 + nodesSorted.length * nodeW + Math.max(0, nodesSorted.length - 1) * colGap;
    const totalH = topArcSpace + nodeH + bottomArcSpace;
    const baseY = topArcSpace;

    const coords = new Map();
    nodesSorted.forEach((node, index) => {
      coords.set(node.name, { x: padX + index * (nodeW + colGap), y: baseY, index });
    });

    const maxEdgeCount = Math.max(1, ...[...edgeStats.values()].map(e => e.count));
    const fwdMarker = `pm-fwd-${++svgCounter}`;
    const loopMarker = `pm-loop-${svgCounter}`;

    let forwardIdx = 0;
    let loopIdx = 0;
    const edgesSVG = [...edgeStats.values()].map(edge => {
      const src = coords.get(edge.from);
      const dst = coords.get(edge.to);
      if (!src || !dst) return '';
      const fromLabel = departmentLabel(edge.from, { short: true });
      const toLabel = departmentLabel(edge.to, { short: true });
      const isLoop = edge.loopCount > 0;
      const strokeW = (1.6 + (edge.count / maxEdgeCount) * 3.2).toFixed(1);
      if (edge.from === edge.to) {
        const cx = src.x + nodeW / 2;
        const y = src.y;
        const d = `M ${cx - 18} ${y} C ${cx - 32} ${y - 42}, ${cx + 32} ${y - 42}, ${cx + 18} ${y - 2}`;
        return `<g class="pm-edge pm-edge-loop"><title>${esc(fromLabel)} → ${esc(toLabel)}: ${edge.loopCount} возвратов</title><path d="${d}" fill="none" stroke-width="${strokeW}" marker-end="url(#${loopMarker})" /><text class="pm-edge-label pm-edge-label-loop" x="${cx}" y="${y - 34}" text-anchor="middle">↻ ${edge.loopCount}</text></g>`;
      }
      if (isLoop) {
        loopIdx++;
        const x1 = src.x + nodeW / 2;
        const y1 = src.y + nodeH;
        const x2 = dst.x + nodeW / 2;
        const y2 = dst.y + nodeH;
        const span = Math.abs(src.index - dst.index);
        const drop = 28 + Math.min(22, span * 10) + (loopIdx % 2) * 8;
        const midX = (x1 + x2) / 2;
        const d = `M ${x1} ${y1} Q ${midX} ${y1 + drop}, ${x2} ${y2 + 2}`;
        const labelY = y1 + drop * 0.56 + 10;
        return `<g class="pm-edge pm-edge-loop"><title>${esc(fromLabel)} → ${esc(toLabel)}: ${edge.loopCount} циклических возвратов</title><path d="${d}" fill="none" stroke-width="${strokeW}" stroke-dasharray="5 3" marker-end="url(#${loopMarker})" /><rect class="pm-badge-bg pm-badge-loop" x="${midX - 20}" y="${labelY - 12}" width="40" height="17" rx="8" /><text class="pm-edge-label pm-edge-label-loop" x="${midX}" y="${labelY}" text-anchor="middle">↻ ${edge.loopCount}</text></g>`;
      }
      if (dst.index === src.index + 1) {
        const x1 = src.x + nodeW;
        const y1 = src.y + nodeH / 2;
        const x2 = dst.x;
        const midX = (x1 + x2) / 2;
        return `<g class="pm-edge pm-edge-forward"><title>${esc(fromLabel)} → ${esc(toLabel)}: ${edge.count} переходов</title><path d="M ${x1} ${y1} L ${x2 - 2} ${y1}" fill="none" stroke-width="${strokeW}" marker-end="url(#${fwdMarker})" /><rect class="pm-badge-bg" x="${midX - 15}" y="${y1 - 21}" width="30" height="16" rx="8" /><text class="pm-edge-label" x="${midX}" y="${y1 - 9}" text-anchor="middle">${edge.count}</text></g>`;
      }
      forwardIdx++;
      const x1 = src.x + nodeW / 2;
      const y1 = src.y;
      const x2 = dst.x + nodeW / 2;
      const y2 = dst.y;
      const lift = 28 + Math.min(24, Math.abs(dst.index - src.index) * 9) + (forwardIdx % 2) * 6;
      const midX = (x1 + x2) / 2;
      const d = `M ${x1} ${y1} Q ${midX} ${y1 - lift}, ${x2} ${y2 - 2}`;
      const labelY = y1 - lift * 0.52 - 4;
      return `<g class="pm-edge pm-edge-forward"><title>${esc(fromLabel)} → ${esc(toLabel)}: ${edge.count} переходов</title><path d="${d}" fill="none" stroke-width="${strokeW}" marker-end="url(#${fwdMarker})" /><rect class="pm-badge-bg" x="${midX - 15}" y="${labelY - 11}" width="30" height="16" rx="8" /><text class="pm-edge-label" x="${midX}" y="${labelY + 1}" text-anchor="middle">${edge.count}</text></g>`;
    }).join('');

    const nodesSVG = nodesSorted.map(node => {
      const pos = coords.get(node.name);
      const shortLabel = departmentLabel(node.name, { short: true });
      const fullLabel = departmentLabel(node.name, { short: false });
      return `<g class="dag-node ${node.hasLoop ? 'dag-node-failed' : 'dag-node-design'}" data-node-code="${esc(node.name)}" transform="translate(${pos.x},${pos.y})">
        <title>${esc(fullLabel)}: ${node.total} обращений${node.hasLoop ? ' (участвует в циклических возвратах)' : ''}</title>
        <rect class="dag-node-box" width="${nodeW}" height="${nodeH}" rx="10" ry="10" />
        <rect class="dag-node-accent" width="5" height="${nodeH}" rx="3" ry="3" />
        <text class="dag-node-title" x="14" y="24">${esc(truncateLabel(shortLabel, 19))}</text>
        <text class="dag-node-sub" x="14" y="42">${node.total} обращ.${node.hasLoop ? ' · петля' : ''}</text>
      </g>`;
    }).join('');

    const loopEdgesTotal = [...edgeStats.values()].reduce((sum, e) => sum + e.loopCount, 0);

    return `<section class="panel builder-block process-map-card">
      <div class="process-map-head">
        <h2>Граф фактических переходов между отделами</h2>
        ${loopEdgesTotal > 0 ? `<span class="process-loop-alert">Циклических возвратов: ${loopEdgesTotal}</span>` : '<span class="process-ok-badge">Циклических возвратов не обнаружено</span>'}
      </div>
      <div class="dag-wrap">
        <div class="dag-scroll workflow-dag-scroll">
          <svg class="dag-svg process-map-svg" viewBox="0 0 ${totalW} ${totalH}" width="${totalW}" height="${totalH}" style="width:100%;height:auto;max-width:${totalW}px;display:block" role="img" aria-label="Карта переходов между подразделениями: ${nodesSorted.length} узлов, циклических возвратов: ${loopEdgesTotal}">
            <defs>
              <marker id="${fwdMarker}" viewBox="0 0 10 10" refX="8" refY="5" markerWidth="6" markerHeight="6" orient="auto-start-reverse">
                <path d="M 0 1 L 10 5 L 0 9 z" class="pm-arrow-fwd" />
              </marker>
              <marker id="${loopMarker}" viewBox="0 0 10 10" refX="8" refY="5" markerWidth="6" markerHeight="6" orient="auto-start-reverse">
                <path d="M 0 1 L 10 5 L 0 9 z" class="pm-arrow-loop" />
              </marker>
            </defs>
            <g>${edgesSVG}</g>
            <g>${nodesSVG}</g>
          </svg>
        </div>
        <div class="dag-legend" aria-hidden="true">
          <span><i class="dag-dot dag-dot-design"></i>Прямой переход</span>
          <span><i class="dag-dot dag-dot-failed"></i>Циклический возврат (петля)</span>
        </div>
      </div>
    </section>`;
  }

  /* ----------------------------------------------------------------------
   * 4. Interactive Pilot Scaling Calculator (#analytics)
   * -------------------------------------------------------------------- */
  let latestAnalyticsReport = null;
  let pilotCalcBound = false;

  function computePilotMetrics(volume, report) {
    const safeVolume = Math.max(500, Math.min(20000, Number(volume) || 5000));
    const rawDeflection = report?.metrics?.deflection?.value;
    const hasMeasuredDeflection = rawDeflection !== null && rawDeflection !== undefined && Number.isFinite(Number(rawDeflection));
    const deflectionPct = hasMeasuredDeflection ? Math.max(0, Math.min(100, Number(rawDeflection))) : 0;

    const activeHours = Number(report?.metrics?.active_hours?.value);
    const activeN = Number(report?.metrics?.active_hours?.sample_size);
    const baselineMin = Number(report?.economic_assumptions?.baseline_minutes ?? report?.economics?.baseline_minutes);

    let handlingMinutes = 10;
    let handlingSource = 'ориентир 10 мин/обращение';
    if (Number.isFinite(activeHours) && activeHours > 0 && Number.isFinite(activeN) && activeN > 0) {
      handlingMinutes = (activeHours * 60) / activeN;
      handlingSource = 'измеренное время операторов';
    } else if (Number.isFinite(baselineMin) && baselineMin > 0) {
      handlingMinutes = baselineMin;
      handlingSource = 'базовая норма организации';
    }

    const autoTickets = Math.round((safeVolume * deflectionPct) / 100);
    const freedHours = (autoTickets * handlingMinutes) / 60;
    const fte = freedHours / 160;
    return {
      volume: safeVolume,
      deflectionPct,
      hasMeasuredDeflection,
      handlingMinutes,
      handlingSource,
      autoTickets,
      freedHours,
      fte
    };
  }

  function clampPilotVolume(raw) {
    const parsed = Number(String(raw ?? '').replace(/\s+/g, ''));
    if (!Number.isFinite(parsed)) return 5000;
    return Math.max(500, Math.min(20000, Math.round(parsed)));
  }

  function renderPilotCalculator(overrideVolume, { syncInput = true } = {}) {
    const slider = $('#pilot-volume-slider');
    const input = $('#pilot-volume-input');
    const volumeLabel = $('#pilot-volume-value');
    const sourceEl = $('#pilot-roi-source');
    const resultsEl = $('#pilot-roi-results');
    if (!slider || !resultsEl) return;

    const rawVolume = overrideVolume !== undefined ? overrideVolume : slider.value;
    const calc = computePilotMetrics(clampPilotVolume(rawVolume), latestAnalyticsReport);
    slider.value = String(calc.volume);
    if (syncInput && input) input.value = String(calc.volume);

    const nf = new Intl.NumberFormat('ru-RU', { maximumFractionDigits: 1 });
    const nfInt = new Intl.NumberFormat('ru-RU', { maximumFractionDigits: 0 });
    const nfFte = new Intl.NumberFormat('ru-RU', { maximumFractionDigits: 2 });

    if (volumeLabel) volumeLabel.textContent = `${nfInt.format(calc.volume)} обращ./мес`;
    if (typeof document.querySelectorAll === 'function') {
      for (const btn of document.querySelectorAll('[data-pilot-volume]')) {
        const active = Number(btn.dataset?.pilotVolume) === calc.volume;
        btn.classList?.toggle?.('is-active', active);
        btn.setAttribute?.('aria-pressed', String(active));
      }
    }
    if (sourceEl) {
      sourceEl.textContent = calc.hasMeasuredDeflection
        ? `Deflection Rate: ${nf.format(calc.deflectionPct)}% · ${nf.format(calc.handlingMinutes)} мин (${calc.handlingSource})`
        : `Подтверждённых автоответов пока нет (0%) · ${nf.format(calc.handlingMinutes)} мин (${calc.handlingSource})`;
    }

    resultsEl.innerHTML = `
      <article class="pilot-kpi">
        <span>Автоматически решено / мес</span>
        <strong>${nfInt.format(calc.autoTickets)}</strong>
        <small>при Deflection Rate ${nf.format(calc.deflectionPct)}%</small>
      </article>
      <article class="pilot-kpi pilot-kpi-accent">
        <span>Высвобождено часов / мес</span>
        <strong>${nf.format(calc.freedHours)} ч</strong>
        <small>${nfInt.format(calc.autoTickets)} × ${nf.format(calc.handlingMinutes)} мин / 60</small>
      </article>
      <article class="pilot-kpi">
        <span>Эквивалент FTE</span>
        <strong>${nfFte.format(calc.fte)}</strong>
        <small>из расчёта 160 рабочих часов / мес</small>
      </article>`;
  }

  function updatePilotCalculator(report) {
    latestAnalyticsReport = report || null;
    if (!pilotCalcBound) {
      const slider = $('#pilot-volume-slider');
      const input = $('#pilot-volume-input');
      if (slider) {
        pilotCalcBound = true;
        slider.addEventListener('input', () => renderPilotCalculator(slider.value, { syncInput: true }));
      }
      if (input) {
        input.addEventListener('input', () => {
          const raw = String(input.value).trim();
          if (raw === '' || !Number.isFinite(Number(raw))) return;
          renderPilotCalculator(clampPilotVolume(raw), { syncInput: false });
        });
        const normalizeInput = () => renderPilotCalculator(clampPilotVolume(input.value), { syncInput: true });
        input.addEventListener('change', normalizeInput);
        input.addEventListener('blur', normalizeInput);
      }
      if (typeof document.querySelectorAll === 'function') {
        for (const btn of document.querySelectorAll('[data-pilot-volume]')) {
          btn.addEventListener?.('click', () => {
            const preset = clampPilotVolume(btn.dataset?.pilotVolume);
            renderPilotCalculator(preset, { syncInput: true });
          });
        }
      }
    }
    renderPilotCalculator(undefined, { syncInput: true });
  }

  /* ----------------------------------------------------------------------
   * 5. Read-only 1C Ticket Context card (operator /tickets/{id})
   * -------------------------------------------------------------------- */
  function renderOneCContextCard(data) {
    if (!data || data.configured !== true || data.found !== true || !data.employee || typeof data.employee !== 'object') {
      return '';
    }
    const emp = data.employee;
    const rows = [
      ['ФИО', emp.full_name || emp.name || emp.fio || emp.Description],
      ['Подразделение', emp.department || emp.unit || emp.subdivision || emp.Department],
      ['Должность / группа', emp.position || emp.role || emp.group || emp.title || emp.Position],
      ['Таб. №', emp.personnel_number || emp.tab_number || emp.employee_id || emp.code || emp.Code],
      ['Корпус', emp.campus || emp.building || emp.location || emp.office || emp.Campus]
    ].filter(([, value]) => value !== undefined && value !== null && String(value).trim() !== '');

    if (!rows.length) return '';

    return `<section class="onec-context-card" aria-label="Контекст из 1С (OData)">
      <header class="onec-context-head">
        <h3>Контекст из 1С (OData)</h3>
        <span class="onec-readonly-badge">Read-only</span>
      </header>
      <dl class="onec-context-grid">${rows.map(([label, value]) => `<div><dt>${esc(label)}</dt><dd>${esc(value)}</dd></div>`).join('')}</dl>
    </section>`;
  }

  async function attachOneCContext(card, ticket) {
    if (!card || !ticket || !api()?.identity?.()) return;
    const owner = `${api().generation()}:${api().identity()}`;
    const ticketId = Number(ticket.id);
    if (!ticketId) return;
    try {
      const data = await api().request(`/api/tickets/${ticketId}/onec-context`);
      if (owner !== `${api()?.generation()}:${api()?.identity()}` || !card.isConnected) return;
      const html = renderOneCContextCard(data);
      if (!html) return;
      card.querySelector('.onec-context-card')?.remove();
      const tpl = document.createElement('template');
      tpl.innerHTML = html;
      const section = tpl.content.firstElementChild;
      const anchor = card.querySelector('.ticket-meta');
      if (anchor) anchor.after(section);
      else card.append(section);
    } catch {
      /* Gracefully degrade when 1C OData context endpoint is not enabled/configured. */
    }
  }

  function init() {
    loadDemoAccounts();
    updatePilotCalculator(null);
  }

  window.FlowOpsWow = {
    init,
    renderAITrace,
    attachAITrace,
    loadDemoAccounts,
    syncDemoSwitcher,
    switchDemoAccount,
    renderWorkflowDAG,
    renderProcessRouteMap,
    computePilotMetrics,
    updatePilotCalculator,
    renderOneCContextCard,
    attachOneCContext
  };
})();
