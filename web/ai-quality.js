(() => {
  'use strict';
  const $ = s => document.querySelector(s);
  const api = () => window.FlowOpsSupport;
  const categories = {correct:'Ответ корректен',wrong_source:'Неверный регламент',unnecessary_question:'Лишнее уточнение',unsupported_fact:'Неподтверждённый факт',wrong_department:'Неверный отдел',service_issue:'Проблема услуги, а не ответа ИИ',other:'Другая причина'};
  let epoch = 0;
  const current = () => `${api()?.identity()}:${api()?.generation()}:${epoch}`;
  function clear() { epoch++; $('#ai-quality-list')?.replaceChildren(); if ($('#ai-quality-status')) $('#ai-quality-status').textContent=''; }
  function node(tag, text, parent) {const el=document.createElement(tag);if(text)el.textContent=text;parent?.append(el);return el;}
  function field(form, label, name, value='', multiline=false) {
    const wrap=node('label',label,form), input=node(multiline?'textarea':'input','',wrap);
    input.name=name;input.value=value;input.maxLength=4000;if(multiline)input.rows=3;
    return input;
  }
  function render(item) {
    const card=node('details','',$('#ai-quality-list'));card.className='panel';
    node('summary',`Тикет #${item.ticket_id} · ${item.approved?'Пример одобрен':item.category?'Разобран':'Ожидает разбора'}`,card);
    node('p',`Обращение: ${item.request}`,card);node('p',`Ответ ИИ: ${item.answer}`,card);
    for(const rating of item.ratings) node('p',`Оценка: ${rating.score}/5. ${rating.comment}`,card);
    const form=node('form','',card),label=node('label','Причина',form),select=node('select','',label);select.name='category';
    for(const [value,text] of Object.entries(categories)){const option=node('option',text,select);option.value=value;}
    select.value=item.category||'other';field(form,'Комментарий проверяющего','note',item.note,true);
    node('p','Напишите новый вымышленный пример без имён, контактов и секретов. Он должен воспроизводить ошибку. Текст обращения автоматически не копируется.',form);
    const sample=item.sample||{};
    field(form,'Обезличенный проверочный запрос','text',sample.text,true);
    field(form,'Ожидаемый код отдела','department',sample.department);
    const pl=node('label','Ожидаемый приоритет',form),priority=node('select','',pl);priority.name='priority';
    for(const [value,text] of [['low','Низкий'],['medium','Средний'],['high','Высокий']]){const o=node('option',text,priority);o.value=value;}priority.value=sample.priority||'medium';
    field(form,'Фрагмент или имя источника в ответе (пусто — автоответ не ожидается)','source',sample.source);
    field(form,'Обязательные фрагменты ответа, по одному на строку','required',(sample.required||[]).join('\n'),true);
    field(form,'Запрещённые фрагменты ответа, по одному на строку','forbidden',(sample.forbidden||[]).join('\n'),true);
    const checkLabel=node('label','',form),check=node('input','',checkLabel);check.type='checkbox';check.name='approved';check.checked=item.approved;checkLabel.append(document.createTextNode(' Одобрить обезличенный пример для проверок'));
    const save=node('button','Сохранить разбор',form);save.type='submit';save.className='secondary-button';
    form.addEventListener('submit',async event=>{
      event.preventDefault();const identity=current();save.disabled=true;
      const values=new FormData(form),lines=name=>String(values.get(name)||'').split('\n').map(x=>x.trim()).filter(Boolean);
      try {
        await api().request(`/api/optimization/ai-quality/${item.message_id}`,{method:'POST',body:JSON.stringify({category:values.get('category'),note:values.get('note'),approved:check.checked,revision:item.revision,sample:{text:values.get('text'),department:values.get('department'),priority:values.get('priority'),source:values.get('source'),required:lines('required'),forbidden:lines('forbidden')}})});
        if(identity===current()){api().notify('Разбор сохранён. Поведение ИИ не изменено');await load();}
      }catch(error){if(identity===current())api().notify(error.message);}finally{if(identity===current())save.disabled=false;}
    });
  }
  async function load() {
    if(api()?.role()!=='admin')return;
    const identity=current(),button=$('#ai-quality-load');button.disabled=true;
    try {const data=await api().request('/api/optimization/ai-quality');if(identity!==current())return;
      $('#ai-quality-list').replaceChildren();$('#ai-quality-status').textContent=data.items.length?`Последние ответы с оценками: ${data.items.length} (до ${data.limit}).`:'Оценённых ответов ИИ пока нет. Оценки появятся после обратной связи сотрудников.';
      data.items.forEach(render);
    }catch(error){if(identity===current())$('#ai-quality-status').textContent=error.message;}finally{button.disabled=false;}
  }
  function init() {
    $('#ai-quality-load')?.addEventListener('click',load);
    $('#ai-quality-export')?.addEventListener('click',async()=>{
      if(api()?.role()!=='admin')return;const identity=current(),button=$('#ai-quality-export');button.disabled=true;
      try {const data=await api().request('/api/optimization/ai-quality/export');if(identity!==current())return;
        if(!data.cases.length){api().notify('Сначала одобрите хотя бы один проверочный пример');return;}
        const url=URL.createObjectURL(new Blob([JSON.stringify(data,null,2)],{type:'application/json'}));const link=node('a','',document.body);link.href=url;link.download='ai-quality-cases.json';link.click();link.remove();setTimeout(()=>URL.revokeObjectURL(url),1000);
      }catch(error){if(identity===current())api().notify(error.message);}finally{button.disabled=false;}
    });
  }
  window.FlowOpsAIQuality={clear};
  if(document.readyState==='loading')document.addEventListener('DOMContentLoaded',init);else init();
})();
