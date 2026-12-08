const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const catalog = require('../web/function-help-data.js');

test('help resolves form-specific field names before general captions', () => {
  assert.match(catalog.lookup({form:'onec-form',name:'mode',title:'Режим'}), /OData/);
  assert.match(catalog.lookup({form:'shadow-filters',name:'mode',title:'Режим'}), /режиму анализа/);
  assert.match(catalog.lookup({form:'unit-form',name:'name',title:'Название'}), /подразделения/);
  assert.match(catalog.lookup({form:'report-editor',name:'report-name',title:'Название'}), /шаблона/);
  assert.match(catalog.lookup({form:'asset-editor',name:'asset-name',title:'Название'}), /объекта/);
});

test('every major workspace feature has authored help for its controls', () => {
  for (const id of ['history-status','queue-search','incidents-refresh','builder-tone',
    'smart-import-submit','sandbox-run','shadow-save','widget-save','create-ingest-key',
    'twin-auto','ai-analyst-reset','analytics-export','workflow-add-node','asset-new',
    'report-run','governance-save-ai','unit-new','organization-save','optimization-refresh',
    'kb-check-run','onec-check']) assert.ok(catalog.lookup({id}), id);
});

test('unknown and prototype names never produce invented help', () => {
  for (const key of ['__proto__','constructor','toString','unknown']) {
    assert.equal(catalog.lookup({id:key,form:key,name:key,title:key}),null);
  }
});

test('explanations distinguish preview, external costs, and actions that create work', () => {
  assert.match(catalog.lookup({id:'sandbox-run'}), /без создания/);
  assert.match(catalog.lookup({id:'ingest-submit'}), /реальный тикет/);
  assert.match(catalog.lookup({id:'shadow-external'}), /тарифицироваться/);
  assert.match(catalog.lookup({id:'report-copy-filters'}), /Период задаётся отдельно/);
  assert.notEqual(catalog.lookup({id:'governance-ai-routing'}),catalog.lookup({title:'Маршрутизация'}));
});

test('help is scoped to workspace controls and preserves native labels and action behavior', () => {
  const source = fs.readFileSync(path.join(__dirname,'../web/function-help.js'),'utf8');
  assert.match(source, /main\.shell, #user-settings/);
  assert.match(source, /nav,/);
  assert.match(source, /\[data-settings-section="evaluation"\]/);
  assert.match(source, /owned\.get\(target\)\?\.isConnected/);
  assert.match(source, /button\.type = 'button'/);
  assert.match(source, /event\.stopPropagation\(\)/);
  assert.match(source, /popover\.textContent = description/);
  assert.match(source, /wrapper\.hidden = record\.target\.hidden/);
});

test('status filter and channel connection cards keep single (i) icons and aligned wrappers', () => {
  const indexHtml = fs.readFileSync(path.join(__dirname, '../web/index.html'), 'utf8');
  const studioCss = fs.readFileSync(path.join(__dirname, '../web/studio.css'), 'utf8');
  const helpJs = fs.readFileSync(path.join(__dirname, '../web/function-help.js'), 'utf8');

  // Ensure Telegram and MAX inputs are inside their labels consistently with Email.
  assert.match(indexHtml, /<label for="builder-telegram-token">Токен бота<input id="builder-telegram-token"/);
  assert.match(indexHtml, /<label for="builder-max-token">Токен бота<input id="builder-max-token"/);
  assert.match(indexHtml, /<label for="builder-mail-hosts">IMAP \/ SMTP серверы<input id="builder-mail-hosts"/);

  // CSS rules exist for .history-filters, .function-help*, and .channel-config-card.
  for (const pattern of [
    /\.history-filters\s*\{[^}]*display:\s*grid/,
    /html\[data-theme=dark\]\s+\.history-filters label/,
    /@media\s*\(max-width:\s*600px\)\s*\{[\s\S]*?\.history-filters\s*\{/,
    /\.function-help-field\s*\{[^}]*position:\s*relative/,
    /\.function-help-caption\s*\{/,
    /\.function-help-inline\.function-help-label\s*\{/,
    /\.channel-config-card\s*\{[^}]*display:\s*flex/,
    /\.channel-actions\s+\.function-help-inline\s*\{[^}]*display:\s*flex/,
    /\.channel-status\.error\s*\{/,
    /html\[data-theme=dark\]\s+\.channel-status\.error\s*\{/,
    /\.key-create-row\s*>\s*\.function-help-label\s*\{/
  ]) {
    assert.match(studioCss, pattern, `Expected studio.css to match ${pattern}`);
  }

  // Minimal DOM harness to run function-help.js decorate() twice and check no duplicates occur.
  const allNodes = [];
  function createNode(tagName, { id = '', className = '', attrs = {}, text = '', htmlFor = '', type = '' } = {}) {
    const classes = new Set(className.split(/\s+/).filter(Boolean));
    const node = {
      nodeType: 1,
      tagName: tagName.toUpperCase(),
      id,
      htmlFor,
      type,
      hidden: false,
      isConnected: true,
      dataset: {},
      attributes: { ...attrs },
      childNodes: [],
      parentNode: null,
      get children() { return this.childNodes.filter(c => c.nodeType === 1); },
      get className() { return [...classes].join(' '); },
      set className(val) { classes.clear(); for (const c of String(val).split(/\s+/).filter(Boolean)) classes.add(c); },
      classList: {
        add: (...cs) => cs.forEach(c => classes.add(c)),
        remove: (...cs) => cs.forEach(c => classes.delete(c)),
        contains: c => classes.has(c),
        toggle: (c, f) => { const next = f ?? !classes.has(c); if (next) classes.add(c); else classes.delete(c); return next; }
      },
      setAttribute(k, v) { this.attributes[k] = String(v); if (k === 'id') this.id = String(v); },
      getAttribute(k) { return this.attributes[k] ?? null; },
      addEventListener() {},
      contains(target) {
        if (target === this) return true;
        return this.childNodes.some(c => c.nodeType === 1 && c.contains(target));
      },
      append(...items) {
        for (const item of items) {
          if (item.parentNode) {
            const idx = item.parentNode.childNodes.indexOf(item);
            if (idx >= 0) item.parentNode.childNodes.splice(idx, 1);
          }
          item.parentNode = this;
          this.childNodes.push(item);
        }
      },
      prepend(...items) {
        for (let i = items.length - 1; i >= 0; i--) {
          const item = items[i];
          if (item.parentNode) {
            const idx = item.parentNode.childNodes.indexOf(item);
            if (idx >= 0) item.parentNode.childNodes.splice(idx, 1);
          }
          item.parentNode = this;
          this.childNodes.unshift(item);
        }
      },
      before(nodeToInsert) {
        const p = this.parentNode;
        if (!p) return;
        const idx = p.childNodes.indexOf(this);
        if (nodeToInsert.parentNode) {
          const oldIdx = nodeToInsert.parentNode.childNodes.indexOf(nodeToInsert);
          if (oldIdx >= 0) nodeToInsert.parentNode.childNodes.splice(oldIdx, 1);
        }
        nodeToInsert.parentNode = p;
        p.childNodes.splice(idx, 0, nodeToInsert);
      },
      remove() {
        if (!this.parentNode) return;
        const idx = this.parentNode.childNodes.indexOf(this);
        if (idx >= 0) this.parentNode.childNodes.splice(idx, 1);
        this.parentNode = null;
      },
      cloneNode() {
        const clone = createNode(this.tagName, { id: this.id, className: this.className, attrs: this.attributes });
        for (const ch of this.childNodes) {
          const clonedChild = ch.nodeType === 3 ? { nodeType: 3, textContent: ch.textContent, parentNode: clone } : ch.cloneNode();
          clonedChild.parentNode = clone;
          clone.childNodes.push(clonedChild);
        }
        return clone;
      },
      get textContent() { return this.childNodes.map(c => c.textContent).join(''); },
      set textContent(v) { this.childNodes = v ? [{ nodeType: 3, textContent: String(v), parentNode: this }] : []; },
      closest(sel) {
        const parts = sel.split(',').map(s => s.trim());
        let cur = this;
        while (cur) {
          for (const part of parts) {
            if (part.startsWith('.') && cur.classList?.contains(part.slice(1))) return cur;
            if (part === cur.tagName?.toLowerCase()) return cur;
            if (part.startsWith('[') && part.endsWith(']')) {
              const eq = part.slice(1, -1).split('=');
              const val = cur.getAttribute?.(eq[0]);
              if (eq.length === 1 ? val !== null : val === eq[1].replace(/"/g, '')) return cur;
            }
          }
          cur = cur.parentNode;
        }
        return null;
      },
      querySelector(sel) { return this.querySelectorAll(sel)[0] || null; },
      querySelectorAll(sel) {
        const parts = sel.split(',').map(s => s.trim());
        const out = [];
        const walk = cur => {
          for (const ch of cur.children) {
            for (const part of parts) {
              if (part === 'input' && ch.tagName === 'INPUT') out.push(ch);
              else if (part === 'select' && ch.tagName === 'SELECT') out.push(ch);
              else if (part === 'textarea' && ch.tagName === 'TEXTAREA') out.push(ch);
              else if (part === 'label' && ch.tagName === 'LABEL') out.push(ch);
              else if (part === 'button:not(.info-trigger)' && ch.tagName === 'BUTTON' && !ch.classList.contains('info-trigger')) out.push(ch);
              else if (part === '.info-trigger' && ch.classList.contains('info-trigger')) out.push(ch);
              else if (part.startsWith('.') && ch.classList.contains(part.slice(1))) out.push(ch);
            }
            walk(ch);
          }
        };
        walk(this);
        return out;
      }
    };
    if (text) node.childNodes.push({ nodeType: 3, textContent: text, parentNode: node });
    allNodes.push(node);
    return node;
  }

  const mainShell = createNode('MAIN', { className: 'shell' });
  const filters = createNode('DIV', { className: 'history-filters' });
  const searchLabel = createNode('LABEL', { className: 'search-field', htmlFor: 'history-search', text: 'Найти обращение' });
  searchLabel.append(createNode('INPUT', { id: 'history-search', type: 'search' }));
  const statusLabel = createNode('LABEL', { htmlFor: 'history-status', text: 'Статус' });
  statusLabel.append(createNode('SELECT', { id: 'history-status' }));
  filters.append(searchLabel, statusLabel);

  const tgCard = createNode('ARTICLE', { className: 'channel-config-card' });
  const tgLabel = createNode('LABEL', { htmlFor: 'builder-telegram-token', text: 'Токен бота' });
  tgLabel.append(createNode('INPUT', { id: 'builder-telegram-token', type: 'password' }));
  const tgActions = createNode('DIV', { className: 'channel-actions' });
  const tgCheckBtn = createNode('BUTTON', { text: 'Проверить связь', type: 'button' });
  tgActions.append(tgCheckBtn);
  tgCard.append(tgLabel, tgActions);

  const mailCard = createNode('ARTICLE', { className: 'channel-config-card' });
  const mailHostsLabel = createNode('LABEL', { htmlFor: 'builder-mail-hosts', text: 'IMAP / SMTP серверы' });
  mailHostsLabel.append(createNode('INPUT', { id: 'builder-mail-hosts' }));
  mailCard.append(mailHostsLabel);

  const widgetLabel = createNode('LABEL', { htmlFor: 'widget-title', text: 'Заголовок' });
  const widgetInput = createNode('INPUT', { id: 'widget-title' });

  const pilotTop = createNode('DIV', { className: 'pilot-calc-top' });
  const pilotLabel = createNode('LABEL', { htmlFor: 'pilot-volume-value', text: 'Объём обращений' });
  const pilotManualInfo = createNode('BUTTON', { className: 'info-trigger', type: 'button', text: 'ⓘ' });
  pilotTop.append(pilotLabel, pilotManualInfo);

  mainShell.append(filters, tgCard, mailCard, widgetLabel, widgetInput, pilotTop);

  const documentStub = {
    readyState: 'complete',
    addEventListener() {},
    getElementById: id => allNodes.find(n => n.id === id) || null,
    createElement: tag => createNode(tag),
    querySelectorAll: sel => sel === 'main.shell, #user-settings' ? [mainShell] : []
  };
  const windowStub = { FlowOpsHelpCatalog: catalog };
  function MutationObserverStub() { return { observe() {} }; }
  vm.runInNewContext(helpJs, { window: windowStub, document: documentStub, MutationObserver: MutationObserverStub });

  // Run decorate a second time to verify idempotency and absence of duplicate (i) buttons.
  windowStub.FlowOpsFunctionHelp.decorate(mainShell);

  assert.equal(filters.querySelectorAll('.info-trigger').length, 2);
  assert.equal(statusLabel.parentNode.className, 'function-help function-help-field');
  assert.equal(statusLabel.parentNode.querySelectorAll('.info-trigger').length, 1);
  assert.equal(statusLabel.querySelector('.function-help-caption')?.textContent, 'Статус');
  assert.equal(tgLabel.parentNode.className, 'function-help function-help-field');
  assert.equal(tgLabel.parentNode.querySelectorAll('.info-trigger').length, 1);
  assert.equal(tgActions.querySelectorAll('.info-trigger').length, 1);
  assert.equal(mailHostsLabel.parentNode.className, 'function-help function-help-field');
  assert.equal(widgetLabel.parentNode.className, 'function-help function-help-inline function-help-label');
  assert.equal(pilotTop.querySelectorAll('.info-trigger').length, 1);
});
