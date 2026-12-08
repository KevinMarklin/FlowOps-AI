(() => {
  'use strict';
  const $=s=>document.querySelector(s),api=()=>window.FlowOpsSupport;
  const esc=v=>String(v??'').replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
  const states={queued:'В очереди',running:'Анализируется',completed:'Завершено',failed:'Ошибка',cancelled:'Остановлено'};
  const modes={local:'Локальный анализ',external:'Яндекс',local_fallback:'Локальный резервный режим',local_privacy:'Локальный анализ: ограничение данных',blocked:'Заблокировано защитой'};
  let epoch=0,settings=null,dirty=false,loading=false,timer=null,lastFilter='',expanded=false;
  const items=new Map(),drafts=new Map();
  const identity=()=>`${api()?.identity()}:${api()?.generation()}:${epoch}`;
  const visible=()=>!document.hidden&&!$('[data-settings-section="shadow"]')?.hidden;
  const status=text=>{if($('#shadow-status'))$('#shadow-status').textContent=text;if(text)api()?.notify?.(text);};
  const number=(v,digits=2)=>v==null?'—':Number(v).toLocaleString('ru-RU',{maximumFractionDigits:digits});
  const accuracy=m=>m?.percent==null?'— (нет проверенных решений)':`${number(m.percent,1)}% · ${m.matched}/${m.reviewed}`;
  function params(){return new URLSearchParams(new FormData($('#shadow-filters'))).toString();}
  function clear(){epoch++;clearTimeout(timer);settings=null;dirty=false;loading=false;lastFilter='';expanded=false;items.clear();drafts.clear();$('#shadow-items')?.replaceChildren();$('#shadow-report')?.replaceChildren();$('#shadow-settings')?.reset();$('#shadow-import-form')?.reset();$('#shadow-filters')?.reset();if($('#shadow-file'))$('#shadow-file').value='';if($('#shadow-mode-status'))$('#shadow-mode-status').textContent='';if($('#shadow-more'))$('#shadow-more').hidden=true;status('');}
  function populate(s){
    settings=s;const c=s.config;
    for(const [id,key]of [['enabled','enabled'],['capture','capture_tickets'],['external','allow_external']])$('#shadow-'+id).checked=c[key];
    for(const [id,key]of [['sample','sample_percent'],['limit','daily_limit'],['minutes','assumed_minutes'],['hourly','hourly_rate'],['currency','currency']])$('#shadow-'+id).value=c[key];
    $('#shadow-input-price').value=c.prices?.input_per_million??'';$('#shadow-output-price').value=c.prices?.output_per_million??'';$('#shadow-price-currency').value=c.prices?.currency||'RUB';
    if(!$('#shadow-source-key').value)$('#shadow-source-key').value='shadow-'+crypto.randomUUID().slice(0,8);
    dirty=false;
  }
  function settingsValue(){
    const input=$('#shadow-input-price').value,output=$('#shadow-output-price').value;
    if((input==='')!==(output===''))throw Error('Укажите оба тарифа модели или оставьте оба поля пустыми');
    return {enabled:$('#shadow-enabled').checked,capture_tickets:$('#shadow-capture').checked,allow_external:$('#shadow-external').checked,sample_percent:Number($('#shadow-sample').value),daily_limit:Number($('#shadow-limit').value),assumed_minutes:Number($('#shadow-minutes').value),hourly_rate:Number($('#shadow-hourly').value),currency:$('#shadow-currency').value,prices:input!==''?{input_per_million:Number(input),output_per_million:Number(output),currency:$('#shadow-price-currency').value}:null};
  }
  function schedule(){clearTimeout(timer);if(visible()&&settings?.config.enabled&&!expanded)timer=setTimeout(refresh,5000);}
  function renderReport(data){
    const r=data.report,s=r.summary,root=$('#shadow-report');
    const metrics=[['Наблюдений в выборке',r.sample_size],['Завершённых анализов',s.count],['С подтверждённым решением',s.reviewed],['Рекомендованный отдел',accuracy(s.department)],['Приоритет',accuracy(s.priority)],['Ответ принят без исправлений',accuracy(s.answer)],['Предложено ответов с источником',s.proposed_answers],['Одобрено кандидатов на автоматизацию',s.accepted_answers]];
    const cells=metrics.map(([label,value])=>`<div><dt>${esc(label)}</dt><dd>${esc(value)}</dd></div>`).join('');
    root.innerHTML=`${data.truncated?'<p class="field-help">Показатели ограничены последними 5000 наблюдениями. Сузьте период или фильтры.</p>':''}<dl class="shadow-metrics">${cells}</dl><p>В очереди в выборке: ${r.states.queued||0} · Анализируется: ${r.states.running||0} · Ошибок: ${r.states.failed||0} · Остановлено: ${r.states.cancelled||0}</p><p>p50: ${number(r.p50_ms,0)} мс · p95: ${number(r.p95_ms,0)} мс. Внешних запросов: ${r.usage.requests}; провайдер сообщил расход для ${r.usage.usage_reported_requests}. Токены вход/выход: ${r.usage.input_tokens}/${r.usage.output_tokens}.</p><div class="shadow-table"><table><caption>Точность по фактическому режиму анализа</caption><thead><tr><th>Режим</th><th>Наблюдений</th><th>Отдел</th><th>Приоритет</th><th>Ответ</th></tr></thead><tbody>${Object.entries(r.modes).map(([mode,v])=>`<tr><th>${esc(modes[mode]||mode)}</th><td>${v.count}</td><td>${esc(accuracy(v.department))}</td><td>${esc(accuracy(v.priority))}</td><td>${esc(accuracy(v.answer))}</td></tr>`).join('')}</tbody></table></div><section class="shadow-forecast"><h3>Сценарный потенциал для этой выборки</h3><p>${r.potential_hours==null?'Укажите предполагаемое время на обращение в настройках, чтобы рассчитать потенциал.':`${s.accepted_answers} одобренных ответов × ${number(r.assumed_minutes)} мин = ${number(r.potential_hours)} ч.`}</p><p>Оценка стоимости времени: ${r.potential_value==null?'не определена':`${number(r.potential_value)} ${esc(r.potential_currency)}`}.</p><p>Расходы модели: ${r.estimated_model_cost==null?'не определены — нет полного usage, тарифа или единой валюты':`${number(r.estimated_model_cost,6)} ${esc(r.cost_currency)}${r.usage.requests===0?' (внешних запросов не было)':''}`}.</p><p class="field-help">${esc(data.note)} Инфраструктурные расходы не вычитаются; стоимость времени и расходы модели в разных валютах не складываются.</p></section>`;
  }
  function reviewValues(form){return {department:form.querySelector('[name="department"]').value,priority:form.querySelector('[name="priority"]').value,answer_acceptable:form.querySelector('[name="answer"]').value===''?null:form.querySelector('[name="answer"]').value==='true',comment:form.querySelector('[name="comment"]').value};}
  function renderItems(){
    const root=$('#shadow-items'),open=new Set([...root.querySelectorAll('details[open]')].map(x=>x.dataset.item));root.replaceChildren();
    if(!items.size){root.textContent='Наблюдений пока нет. Включите режим и импортируйте обращения либо дождитесь новых тикетов после включения сбора.';return;}
    for(const item of [...items.values()].sort((a,b)=>b.id-a.id)){
      const card=document.createElement('details');card.className='shadow-item';card.dataset.item=String(item.id);card.open=open.has(String(item.id));const p=item.prediction;
      card.innerHTML=`<summary>${esc(item.source)} · ${esc(item.source_key)} · ${esc(states[item.state]||item.state)}</summary><p>${item.cohort==='captured'?'Новый тикет FlowOps':'Импорт из существующего процесса'} · ${esc(new Date(item.created_at).toLocaleString('ru-RU'))}${item.ticket_id?` · <a href="/tickets/${Number(item.ticket_id)}">Открыть исходный тикет</a>`:''}</p><h3>Исходные сведения</h3><pre>${esc(item.text)}</pre>${p?`<h3>Теневой прогноз</h3><p>${esc(modes[p.mode]||p.mode)} · ${esc(p.provider)} ${esc(p.model)} · ${p.elapsed_ms} мс</p><p>Отдел: ${esc(p.department)} · Приоритет: ${esc(p.priority)} · Источник: ${esc(p.source||'нет')}</p>${p.note?`<p class="field-help">${esc(p.note)}</p>`:''}<pre>${esc(p.answer||'Ответ по регламенту не предложен')}</pre>`:''}${item.error?`<p role="status">${esc(item.error)}</p>`:''}`;
      if(item.state==='completed'&&p){
        const draft=drafts.get(item.id),review=draft?.review||item.review||{},form=document.createElement('form');form.className='shadow-review';form.dataset.revision=draft?.revision??item.revision;
        const departments=[...new Set(['General','Unassigned',...(settings?.departments||[]).map(d=>d.name),...(review.department?[review.department]:[])])];
        form.innerHTML=`<h3>Фактическое решение специалиста</h3><div class="org-form-grid"><label>Фактический код отдела<select name="department"><option value="">Не подтверждён</option>${departments.map(d=>`<option value="${esc(d)}">${esc(d)}</option>`).join('')}</select></label><label>Фактический приоритет<select name="priority"><option value="">Не подтверждён</option><option value="low">Низкий</option><option value="medium">Средний</option><option value="high">Высокий</option></select></label><label>Ответ пригоден без исправлений?<select name="answer" ${p.answer&&p.source&&!p.blocked?'':'disabled'}><option value="">Не оценивался</option><option value="true">Да</option><option value="false">Нет</option></select></label></div><label>Комментарий к проверке<textarea name="comment" rows="2" maxlength="2000">${esc(review.comment||'')}</textarea></label><button type="submit" class="secondary-button">Сохранить проверку</button>`;
        form.querySelector('[name="department"]').value=review.department||'';form.querySelector('[name="priority"]').value=review.priority||'';form.querySelector('[name="answer"]').value=review.answer_acceptable==null?'':String(review.answer_acceptable);
        form.addEventListener('input',()=>drafts.set(item.id,{revision:Number(form.dataset.revision),review:reviewValues(form)}));
        form.addEventListener('submit',async event=>{event.preventDefault();const owner=identity(),button=form.querySelector('button[type="submit"]');button.disabled=true;form.inert=true;try{const saved=await api().request(`/api/optimization/shadow/items/${item.id}/review`,{method:'POST',body:JSON.stringify({revision:Number(form.dataset.revision),review:reviewValues(form)})});if(owner!==identity())return;form.dataset.revision=String(saved.revision);drafts.delete(item.id);expanded=false;status('Решение специалиста сохранено. Рабочий тикет не изменён.');await refresh();}catch(e){if(owner===identity())status(e.message);}finally{if(owner===identity()){form.inert=false;button.disabled=false;}}});
        card.append(form);
      }
      root.append(card);
    }
  }
  async function refresh(force=false){
    if(api()?.role()!=='admin'||loading||expanded)return;const owner=identity(),query=params();loading=true;
    try{
      const [s,list,report]=await Promise.all([api().request('/api/optimization/shadow/settings'),api().request('/api/optimization/shadow/items?'+query),api().request('/api/optimization/shadow/report?'+query)]);
      if(owner!==identity())return;
      if(!dirty)populate(s);
      $('#shadow-mode-status').textContent=`${s.config.enabled?'Режим включён':'Режим выключен'}. Анализов сегодня (UTC): ${s.analyses_today}/${s.config.daily_limit}. В очереди: ${s.pending}.${s.config.enabled&&s.config.capture_tickets&&s.capture_since?' Сбор новых тикетов с '+new Date(s.capture_since).toLocaleString('ru-RU')+'.':''}${dirty?' Есть несохранённые настройки.':''}`;
      $('#shadow-import').disabled=!s.config.enabled;
      items.clear();lastFilter=query;for(const item of list.items)items.set(item.id,item);$('#shadow-more').hidden=!list.has_more;
      renderReport(report);if(force||(!document.activeElement?.closest('.shadow-review')&&!$('#shadow-items').querySelector('details[open]')))renderItems();schedule();
    }catch(e){if(owner===identity())status(e.message);}finally{if(owner===identity())loading=false;}
  }
  async function importData(data){
    const owner=identity();const result=await api().request('/api/optimization/shadow/import',{method:'POST',body:JSON.stringify(data)});if(owner!==identity())return;
    expanded=false;status(`Добавлено: ${result.accepted}. Повторов: ${result.duplicates}. Не вошло в выборку: ${result.sampled_out}.`);await refresh();
  }
  function init(){
    $('#shadow-settings')?.addEventListener('input',()=>{dirty=true;});
    $('#shadow-settings')?.addEventListener('submit',async event=>{event.preventDefault();const owner=identity(),button=$('#shadow-save');button.disabled=true;try{const saved=await api().request('/api/optimization/shadow/settings',{method:'PUT',body:JSON.stringify({config:settingsValue(),revision:settings?.revision??0})});if(owner!==identity())return;populate(saved);expanded=false;status(saved.config.enabled?'Shadow Mode включён. Прогнозы не меняют рабочие процессы.':'Shadow Mode выключен. Новые анализы не запускаются; активный вызов может успеть завершиться.');await refresh();}catch(e){if(owner===identity())status(e.message);}finally{if(owner===identity())button.disabled=false;}});
    $('#shadow-discard')?.addEventListener('click',()=>{dirty=false;expanded=false;refresh();});
    $('#shadow-refresh')?.addEventListener('click',()=>{expanded=false;refresh(true);});
    $('#shadow-source-key').value='shadow-'+crypto.randomUUID().slice(0,8);
    $('#shadow-import-form')?.addEventListener('submit',async event=>{event.preventDefault();const owner=identity(),button=$('#shadow-import');button.disabled=true;try{await importData({source:$('#shadow-source').value.trim(),items:[{id:$('#shadow-source-key').value.trim(),text:$('#shadow-text').value.trim()}]});}catch(e){if(owner===identity())status(e.message);}finally{if(owner===identity())button.disabled=!settings?.config.enabled;}});
    $('#shadow-file')?.addEventListener('change',async event=>{const owner=identity(),input=event.target,file=input.files?.[0];if(!file)return;try{if(file.size>1048576)throw Error('Файл должен быть не больше 1 МБ');const data=JSON.parse(await file.text());if(owner!==identity())return;await importData(data);}catch(e){if(owner===identity())status(e.message);}finally{input.value='';}});
    $('#shadow-filters')?.addEventListener('change',()=>{expanded=false;items.clear();lastFilter='';refresh(true);});$('#shadow-filters')?.addEventListener('submit',event=>event.preventDefault());
    $('#shadow-more')?.addEventListener('click',async()=>{if(!items.size||loading)return;expanded=true;clearTimeout(timer);const owner=identity(),button=$('#shadow-more');button.disabled=true;try{const before=Math.min(...items.keys());const data=await api().request('/api/optimization/shadow/items?'+params()+'&before='+before);if(owner!==identity())return;for(const item of data.items)items.set(item.id,item);button.hidden=!data.has_more;renderItems();}catch(e){if(owner===identity())status(e.message);}finally{button.disabled=false;}});
    $('#shadow-download')?.addEventListener('click',async()=>{const owner=identity();try{const data=await api().request('/api/optimization/shadow/report?'+params());if(owner!==identity())return;const url=URL.createObjectURL(new Blob([JSON.stringify(data,null,2)],{type:'application/json'}));const a=document.createElement('a');a.href=url;a.download='shadow-report.json';a.click();setTimeout(()=>URL.revokeObjectURL(url),1000);}catch(e){if(owner===identity())status(e.message);}});
    document.addEventListener('visibilitychange',()=>{if(visible())refresh();});
  }
  window.FlowOpsShadow={refresh,clear};if(document.readyState==='loading')document.addEventListener('DOMContentLoaded',init);else init();
})();
