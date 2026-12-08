(() => {
 'use strict';
 const $=s=>document.querySelector(s),api=()=>window.FlowOpsSupport;
 const owner=()=>`${api()?.generation()}:${api()?.identity()}`;
 const esc=v=>String(v??'').replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
 let epoch=0;
 const kinds={measured:'Измерено',calculated:'Рассчитано',estimate:'Оценка',unavailable:'Нет данных'};
 function format(m){if(m.value===null||m.value===undefined)return 'Нет данных';const n=new Intl.NumberFormat('ru-RU',{maximumFractionDigits:2}).format(m.value);return n+({seconds:' с',hours:' ч',percent:' %',score_1_5:' / 5',count:'',months:' мес.'}[m.unit]??' '+m.unit);}
 function busy(value){const form=$('#ai-analyst-form');form.querySelector('[type="submit"]').disabled=value;form.elements.question.readOnly=value;form.setAttribute('aria-busy',String(value));}
 function clear(){epoch++;$('#ai-analyst-form')?.reset();if($('#ai-analyst-form'))busy(false);$('#ai-analyst-result')?.replaceChildren();if($('#ai-analyst-status'))$('#ai-analyst-status').textContent='';}
 function render(data){const root=$('#ai-analyst-result');root.replaceChildren();if(data.plan.questions?.length){root.innerHTML='<section class="panel builder-block"><h2>Уточните вопрос</h2><ul>'+data.plan.questions.map(q=>`<li>${esc(q)}</li>`).join('')+'</ul><p>Измените вопрос выше и повторите анализ.</p></section>';return;}
  const report=data.report,plan=data.plan,metrics=Object.entries(report.metrics),labels=data.labels;
  const applied=[['Отдел',plan.department?api().departmentLabel(plan.department):'Все'],['Статус',({new:'Новые',in_progress:'В работе',open:'Все открытые',closed:'Закрытые'})[plan.status]],['Приоритет',({low:'Низкий',medium:'Средний',high:'Высокий'})[plan.priority]],['Канал',plan.channel?api().channelLabel(plan.channel):''],['Обработка',({manual:'Вручную',automatic:'Автоматически',assisted:'С ИИ',pending:'Ожидают работы'})[plan.processing]],['SLA',({met:'Без нарушения',breached:'Нарушен',unconfigured:'Не задан'})[plan.sla]]].filter(([,v])=>v).map(([k,v])=>`${k}: ${v}`).join(' · ');
  root.innerHTML=`<section class="panel builder-block"><h2>Результат расчёта</h2><p>${esc(plan.from)} — ${esc(plan.to)} · ${esc(report.timezone)}</p><p>${esc(applied)}</p><div class="table-wrap"><table class="keys-table"><thead><tr><th>Показатель</th><th>Значение</th><th>Тип</th><th>Выборка</th></tr></thead><tbody>${metrics.map(([key,m])=>`<tr id="analyst-metric-${esc(key)}"><th scope="row">${esc(labels[key])}</th><td>${esc(format(m))}</td><td>${esc(kinds[m.kind]||m.kind)}</td><td>${Number(m.sample_size)||0}</td></tr>`).join('')}</tbody></table></div><div id="analyst-chart"></div><details><summary>Методики и источники</summary>${metrics.map(([key,m])=>`<h3>${esc(labels[key])}</h3><p>${esc(m.method)}</p><p>${esc(m.source)}</p>`).join('')}</details></section>`;
  const points=plan.group_by==='day'?report.by_day:plan.group_by==='department'?report.by_department:report.by_channel;
  if(plan.group_by!=='none'&&points?.length){const chart=$('#analyst-chart');chart.innerHTML='<h3>Количество созданных обращений</h3>'+window.FlowOpsDashboards.lineChart(points.map(p=>({...p,value:p.total,label:plan.group_by==='department'?api().departmentLabel(p.key):plan.group_by==='channel'?api().channelLabel(p.key):p.key})),{dimension:plan.group_by,measure:'total'});}
  if(data.advice?.recommendations?.length){const section=document.createElement('section');section.className='panel builder-block';section.innerHTML='<h2>Рекомендации ИИ для проверки</h2><p>Предложения не устанавливают причины и не запускают действия.</p><ul>'+data.advice.recommendations.map(r=>`<li>${esc(r.action)} <a href="#analyst-metric-${esc(r.metric_id)}">Основание: ${esc(labels[r.metric_id])}</a></li>`).join('')+'</ul>';root.append(section);}
  const section=document.createElement('section');section.className='panel builder-block';section.innerHTML='<h2>Ограничения</h2><ul>'+[...data.warnings,...report.limitations].map(text=>`<li>${esc(text)}</li>`).join('')+'</ul>';root.append(section);
  const link=document.createElement('button');link.type='button';link.className='secondary-button';link.textContent='Открыть аналитику';link.onclick=()=>{document.querySelector('.tab[data-tab="analytics"]').click();const filters={};for(const key of ['from','to','department','status','priority','channel','processing','sla'])filters[key]=plan[key]||'';window.FlowOpsAnalytics.applyFilters(filters);};root.append(link);
 }
 function init(){const form=$('#ai-analyst-form');if(!form)return;window.FlowOpsDashboards?.bindChartTooltips($('#ai-analyst-result'));$('#ai-analyst-reset').onclick=clear;
  form.addEventListener('input',()=>{epoch++;$('#ai-analyst-result').replaceChildren();$('#ai-analyst-status').textContent='';});
  form.onclick = event => {
    const example = event.target.closest('[data-analyst-example]');
    if (!example || form.querySelector('[type="submit"]').disabled) return;
    const field = form.elements.question;
    field.value = example.textContent.trim();
    field.dispatchEvent(new Event('input', {bubbles: true}));
    field.focus();
  };
  form.onsubmit=async e=>{e.preventDefault();if(form.querySelector('[type="submit"]').disabled)return;const identity=owner(),version=++epoch;busy(true);$('#ai-analyst-result').replaceChildren();$('#ai-analyst-status').textContent='ИИ готовит план и рассчитывает показатели…';try{const data=await api().request('/api/analytics/assistant',{method:'POST',body:JSON.stringify({question:form.elements.question.value})});if(identity!==owner()||version!==epoch)return;render(data);$('#ai-analyst-status').textContent=data.report?'Расчёт готов. Проверьте применённые фильтры и методики.':'Нужно уточнить вопрос.';}catch(error){if(identity===owner()&&version===epoch)$('#ai-analyst-status').textContent=error.message;}finally{if(identity===owner()&&version===epoch)busy(false);}};
 }
 window.FlowOpsAIAnalyst={clear};if(document.readyState==='loading')document.addEventListener('DOMContentLoaded',init);else init();
})();
