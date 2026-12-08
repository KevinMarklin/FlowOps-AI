(() => {
  'use strict';
  const catalog = window.FlowOpsHelpCatalog;
  if (!catalog) return;
  const owned = new WeakMap();
  let sequence = 0;
  function titleOf(target) {
    const copy = target.cloneNode(true);
    for (const child of copy.querySelectorAll('input, select, textarea, .info-trigger, .info-popover, .field-help, svg')) child.remove();
    return copy.textContent.replace(/\s+/g, ' ').trim().replace(/\s*\*$/, '');
  }
  function eligible(target) {
    if (target.dataset?.functionHelp === 'true') return false;
    if (target.closest('nav, [data-settings-section="evaluation"], .info-popover, .function-help, .evaluation-help, .heading-with-info, [role="dialog"], .reply-form, .ticket-row, .history-row')) {
      return false;
    }
    if (target.tagName === 'LABEL' && target.closest('.pilot-calc-top')?.querySelector('.info-trigger')) {
      return false;
    }
    return true;
  }
  function decorate(root) {
    if (!root?.querySelectorAll) return;
    for (const target of root.querySelectorAll('label, button:not(.info-trigger), th, .dashboard-widget h3')) {
      if (!eligible(target) || owned.get(target)?.isConnected) continue;
      const field = target.tagName === 'LABEL'
        ? target.querySelector('input, select, textarea') || document.getElementById(target.htmlFor)
        : null;
      const title = titleOf(target);
      const description = catalog.lookup({id: field?.id || (field?.dataset.ai ? `governance-ai-${field.dataset.ai}` : target.id), form: field?.form?.id || target.closest('form')?.id, name: field?.name || field?.dataset.prop || field?.dataset.node || field?.dataset.meta, scope: field?.closest('#governance-fields, #governance-routes, #governance-sla, #governance-escalations')?.id, title});
      if (!description || !title) continue;
      const isFieldLabel = target.tagName === 'LABEL' && field && target.contains(field);
      const isStandaloneLabel = target.tagName === 'LABEL' && !isFieldLabel;
      const wrapper = document.createElement('span');
      wrapper.className = 'function-help' + (isFieldLabel ? ' function-help-field' : isStandaloneLabel ? ' function-help-inline function-help-label' : ' function-help-inline');
      wrapper.hidden = target.hidden;
      const button = document.createElement('button');
      button.type = 'button';
      button.className = 'info-trigger';
      button.textContent = 'i';
      const id = `function-help-${++sequence}`;
      button.setAttribute('popovertarget', id);
      button.setAttribute('aria-label', `Подсказка: ${title}`);
      button.setAttribute('aria-expanded', 'false');
      // Help does not submit forms or trigger delegated business actions.
      button.addEventListener('click', event => event.stopPropagation());
      const popover = document.createElement('span');
      popover.id = id;
      popover.className = 'info-popover';
      popover.setAttribute('popover', 'auto');
      popover.textContent = description;
      if (['TH', 'H3'].includes(target.tagName)) {
        wrapper.append(button, popover);
        target.append(wrapper);
      } else {
        target.before(wrapper);
        wrapper.append(target, button, popover);
      }
      if (isFieldLabel) {
        const check = ['checkbox', 'radio'].includes(field.type);
        wrapper.classList.toggle('function-help-check', check);
        if (!check) {
          const caption = document.createElement('span');
          caption.className = 'function-help-caption';
          for (const node of [...target.childNodes]) if (node.nodeType === 3 && node.textContent.trim()) caption.append(node);
          if (caption.childNodes.length) target.prepend(caption);
        }
      }
      if (target.dataset) target.dataset.functionHelp = 'true';
      owned.set(target, wrapper);
    }
  }
  window.FlowOpsFunctionHelp = { decorate };
  function init() {
    const roots = [...document.querySelectorAll('main.shell, #user-settings')];
    roots.forEach(decorate);
    const observer = new MutationObserver(records => {
      for (const record of records) {
        if (record.type === 'attributes') {
          const wrapper = owned.get(record.target);
          if (wrapper) wrapper.hidden = record.target.hidden;
          continue;
        }
        // Scan only the changed container, never the whole workspace per update.
        if (record.target.closest?.('.info-popover, .function-help')) continue;
        if (record.addedNodes.length) decorate(record.target);
      }
    });
    for (const root of roots) observer.observe(root, {childList: true, subtree: true, attributes: true, attributeFilter: ['hidden']});
  }
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', init);
  else init();
})();
