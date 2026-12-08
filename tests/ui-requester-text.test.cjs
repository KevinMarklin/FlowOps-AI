const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');
const source = fs.readFileSync(require.resolve('../web/dialogue.js'), 'utf8');
const start = source.indexOf('  function splitEmployeeMessage(');
const end = source.indexOf('  function replyRequest(', start);
const context = {};
vm.runInNewContext(source.slice(start, end) + ';this.split=splitEmployeeMessage;', context);
test('requester sees answers without the internal clarification heading in older messages', () => {
  const raw = 'Получить справку\r\n\r\nУточнения заявителя:\r\nВ каком формате? Бумажном\r\nДля чего? Для поездки';
  const result = context.split(raw, false);
  assert.doesNotMatch(result.text, /Уточнения заявителя/);
  assert.match(result.text, /Получить справку/);
  assert.match(result.text, /В каком формате\? Бумажном/);
  assert.match(result.text, /Для чего\? Для поездки/);
  assert.match(context.split(raw, true).text, /Уточнения заявителя:/);
});
test('ordinary prose and separate skipped clarification notes retain their content', () => {
  const raw = 'В тексте упомянуты уточнения заявителя: пример';
  assert.equal(context.split(raw, false).text, raw);
  const result = context.split('Сообщение\nУточнения пропущены: данных нет', false);
  assert.equal(result.text, 'Сообщение');
  assert.equal(result.skippedNote, 'Уточнения пропущены: данных нет');
});
