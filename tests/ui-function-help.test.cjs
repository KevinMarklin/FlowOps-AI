const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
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
  const source = fs.readFileSync(require('node:path').join(__dirname,'../web/function-help.js'),'utf8');
  assert.match(source, /main\.shell, #user-settings/);
  assert.match(source, /nav,/);
  assert.match(source, /\[data-settings-section="evaluation"\]/);
  assert.match(source, /owned\.get\(target\)\?\.isConnected/);
  assert.match(source, /button\.type = 'button'/);
  assert.match(source, /event\.stopPropagation\(\)/);
  assert.match(source, /popover\.textContent = description/);
  assert.match(source, /wrapper\.hidden = record\.target\.hidden/);
});
