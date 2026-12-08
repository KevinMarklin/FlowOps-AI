(() => {
 'use strict';
 const api=()=>window.FlowOpsSupport;
 const owner=()=>`${api()?.generation()}:${api()?.identity()}`;
 const esc=v=>String(v??'').replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));

 function cleanup(root=document){
  if(!root?.querySelectorAll)return;
  for(const wrap of [...root.querySelectorAll('.reply-input-wrap')]){
   const textarea=wrap.querySelector('textarea');
   if(textarea&&wrap.parentNode)wrap.before(textarea);
   wrap.remove();
  }
  for(const widget of [...root.querySelectorAll('.ticket-attachments')]){
   widget.remove();
  }
 }

 async function attach(container,ticket){
  if(!container||!ticket)return;
  const ticketId=Number(ticket.id);
  const closed=['closed','auto_resolved'].includes(ticket.status);
  const composer=container.querySelector('.reply-composer')||container.querySelector('[data-dialogue-form]');
  if(composer)cleanup(composer);

  const root=document.createElement('section');
  root.className='panel builder-block ticket-fields-panel';
  root.hidden=true;
  root.innerHTML='<h2>Параметры и дополнительные данные</h2><p data-fields-status role="status" class="field-help"></p><div data-asset-summary></div><div data-meta-container></div><form data-fields></form>';
  container.append(root);

  const widget=document.createElement('div');
  widget.className='ticket-attachments';
  widget.dataset.ticketId=String(ticketId);
  if(closed)widget.hidden=true;
  widget.innerHTML=`<div class="attachment-toolbar"><button type="button" class="attachment-clip secondary-button" aria-label="Прикрепить файл" title="Прикрепить PDF, PNG, JPEG или текст до 5 МБ" ${closed?'hidden':''}><svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" aria-hidden="true"><path d="M21.44 11.05l-9.19 9.19a6 6 0 0 1-8.49-8.49l10-10a4 4 0 0 1 5.66 5.66l-10 10a2 2 0 0 1-2.83-2.83l9.19-9.19"/></svg></button><span class="field-help">${closed?'Вложения':'PDF, PNG, JPEG или текст · до 5 МБ'}</span></div><input data-upload type="file" accept="application/pdf,image/png,image/jpeg,text/plain" hidden><ul data-files hidden></ul><p data-status role="status"></p>`;

  if(composer&&!closed){
   const send=composer.querySelector('[data-action="reply"],button[type="submit"]');
   if(send)composer.insertBefore(widget,send);
   else composer.append(widget);
  }else{
   const target=container.querySelector('.ticket-card')||container;
   target.append(widget);
  }

  const identity=owner();
  const valid=()=>identity===owner()&&root.isConnected&&widget.isConnected;
  const status=widget.querySelector('[data-status]');
  const fieldsStatus=root.querySelector('[data-fields-status]');
  const form=root.querySelector('[data-fields]');
  const metaContainer=root.querySelector('[data-meta-container]');
  const assetSummary=root.querySelector('[data-asset-summary]');
  const uploadInput=widget.querySelector('[data-upload]');
  const clipButton=widget.querySelector('.attachment-clip');
  let revision=0,definition=null,attachments=[];

  uploadInput.disabled=closed;
  clipButton.addEventListener('click',()=>{if(!uploadInput.disabled)uploadInput.click();});
  if(composer&&!closed){
   const input=composer.querySelector('textarea');
   if(input&&!input.closest('.reply-input-wrap')){
    const wrap=document.createElement('span');
    wrap.className='reply-input-wrap';
    input.before(wrap);
    wrap.append(input,clipButton);
   }
  }

  const files=()=>{
   const listEl=widget.querySelector('[data-files]');
   if(!listEl)return;
   listEl.innerHTML=attachments.map(f=>`<li><a class="ticket-inline-link" href="/api/tickets/${ticketId}/attachments/${encodeURIComponent(f.id)}" download>${esc(f.filename)}</a> · ${Math.ceil((Number(f.size)||0)/1024)} КБ</li>`).join('')||'';
   listEl.hidden=attachments.length===0;
   if(closed)widget.hidden=attachments.length===0;
  };

  uploadInput.addEventListener('change',async event=>{
   const input=event.target,file=input.files?.[0];
   if(!file||input.disabled)return;
   if(!valid()){input.value='';return;}
   if(file.size>5*1024*1024){status.textContent='Файл больше 5 МБ';input.value='';return;}
   input.disabled=true;
   try{
    await api().request(`/api/tickets/${ticketId}/attachments`,{method:'POST',headers:{'Content-Type':'application/octet-stream','X-Filename':encodeURIComponent(file.name)},body:file});
    if(!valid())return;
    attachments=await api().request(`/api/tickets/${ticketId}/attachments`);
    if(valid()){
     files();
     for(const field of definition?.fields||[]){
      if(field.type!=='attachment')continue;
      const row=[...form.querySelectorAll('[data-field]')].find(r=>r.dataset.field===field.id),select=row?.querySelector('select');
      if(!select)continue;
      const previous=select.value;
      select.innerHTML='<option value="">Не выбрано</option>'+attachments.map(a=>`<option value="${esc(a.id)}">${esc(a.filename)}</option>`).join('');
      select.value=previous;
     }
     status.textContent='Вложение сохранено';
    }
   }catch(e){
    if(valid())status.textContent=e.message;
   }finally{
    input.value='';
    input.disabled=closed;
   }
  });

  try{
   const [globalSchema,data,list,directory]=await Promise.all([
    api().request('/api/v1/organization/ticket-form').catch(()=>({fields:[]})),
    api().request(`/api/tickets/${ticketId}/fields`),
    api().request(`/api/tickets/${ticketId}/attachments`).catch(()=>[]),
    api().request('/api/v1/organization/directory').catch(()=>({members:[],units:[]}))
   ]);
   if(!valid())return;
   const schema=data.form||globalSchema||{fields:[]};
   const fields=Array.isArray(schema.fields)?schema.fields:[];
   const members=Array.isArray(directory?.members)?directory.members:[];
   const units=Array.isArray(directory?.units)?directory.units:[];
   definition=schema;
   revision=data.revision||0;
   attachments=Array.isArray(list)?list:[];
   files();

   let hasAsset=false;
   const asset=data.asset||ticket.asset;
   if(asset&&typeof asset==='object'&&(asset.name||asset.description||asset.id)){
    hasAsset=true;
    assetSummary.innerHTML=`<div class="ticket-asset-box"><strong>Объект: ${esc(asset.name||asset.id)}</strong>${asset.description?`<p class="muted">${esc(asset.description)}</p>`:''}</div>`;
   }else if(data.metadata?.asset_id||ticket.asset_id){
    hasAsset=true;
    assetSummary.innerHTML=`<div class="ticket-asset-box"><strong>Объект: ${esc(data.metadata?.asset_id||ticket.asset_id)}</strong></div>`;
   }

   const isOperator=['admin','operator'].includes(api()?.role());
   const metadata=data.metadata||{};
   let metaHTML='';
   const summaryBits=[];
   if(isOperator){
    const operators=members.filter(m=>['admin','operator'].includes(m.role));
    const currentAssignee=operators.find(m=>m.id===metadata.assignee_id);
    if(currentAssignee)summaryBits.push(`Исполнитель: ${currentAssignee.name}`);
    else if(metadata.assignee_id)summaryBits.push('Исполнитель назначен');
    metaHTML+=`<label>Исполнитель<select data-meta="assignee_id"><option value="">Не назначен</option>${operators.map(m=>`<option value="${esc(m.id)}" ${metadata.assignee_id===m.id?'selected':''}>${esc(m.name)}</option>`).join('')}${metadata.assignee_id&&!operators.some(m=>m.id===metadata.assignee_id)?`<option value="${esc(metadata.assignee_id)}" selected>Назначенный исполнитель</option>`:''}</select></label>`;
   }
   for(const [kind,key,label] of [['statuses','workflow_status','Статус процесса'],['categories','category','Категория'],['types','ticket_type','Тип обращения'],['priorities','priority_id','Приоритет'],['tags','tags','Теги']]){
    if(!schema[kind]?.length)continue;
    const value=metadata[key];
    if(Array.isArray(value)&&value.length){
     const names=value.map(v=>schema[kind].find(i=>i.id===v)?.label||v);
     summaryBits.push(`${label}: ${names.join(', ')}`);
    }else if(value){
     const found=schema[kind].find(i=>i.id===value);
     summaryBits.push(`${label}: ${found?.label||value}`);
    }
    metaHTML+=`<label>${esc(label)}<select data-meta="${esc(key)}" ${kind==='tags'?'multiple':''}>${kind==='tags'?'':'<option value="">Не выбрано</option>'}${schema[kind].map(item=>`<option value="${esc(item.id)}" ${(Array.isArray(value)?value.includes(item.id):value===item.id)?'selected':''}>${esc(item.label)}</option>`).join('')}</select></label>`;
   }

   if(metaHTML){
    const drawer=document.createElement('details');
    drawer.className='ticket-metadata-drawer';
    const summaryText=summaryBits.length?`Параметры обращения · ${summaryBits.join(' · ')}`:'Параметры обращения и исполнитель';
    drawer.innerHTML=`<summary>${esc(summaryText)}</summary><form class="ticket-metadata-form"><div class="org-form-grid">${metaHTML}</div><label data-meta-reason hidden>Причина закрытия<select>${(api()?.closureReasons?.()||[]).map(([id,label])=>`<option value="${esc(id)}">${esc(label)}</option>`).join('')}</select></label><button type="submit" class="secondary-button">Сохранить параметры</button></form>`;
    metaContainer.append(drawer);
    const meta=drawer.querySelector('.ticket-metadata-form');
    const editable=!closed&&isOperator;
    meta.querySelectorAll('input,select,button').forEach(el=>{el.disabled=!editable;});
    meta.addEventListener('change',()=>{
     const chosen=meta.querySelector('[data-meta="workflow_status"]')?.value;
     const reasonWrap=meta.querySelector('[data-meta-reason]');
     if(reasonWrap)reasonWrap.hidden=!schema.statuses?.some(s=>s.id===chosen&&s.state==='closed');
    });
    meta.addEventListener('submit',async event=>{
     event.preventDefault();
     const button=meta.querySelector('button[type="submit"]');
     if(!button||button.disabled)return;
     button.disabled=true;
     const patch={};
     for(const el of meta.querySelectorAll('[data-meta]')){
      const key=el.dataset.meta;
      const value=el.multiple?[...el.selectedOptions].map(o=>o.value).filter(Boolean):el.value;
      if(JSON.stringify(value)!==JSON.stringify(metadata[key]??(el.multiple?[]:'')))patch[key]=value;
     }
     const reasonWrap=meta.querySelector('[data-meta-reason]');
     if(reasonWrap&&!reasonWrap.hidden){
      patch.closure_reason=reasonWrap.querySelector('select').value;
     }
     try{
      if(Object.keys(patch).length){
       await api().request(`/api/tickets/${ticketId}`,{method:'PATCH',body:JSON.stringify(patch)});
       if(!valid())return;
       Object.assign(metadata,patch);
       fieldsStatus.textContent='Параметры обращения сохранены';
       api().notify?.('Параметры обращения сохранены');
       api().ticketUpdated?.(ticketId,patch);
      }else{
       fieldsStatus.textContent='Изменений нет';
      }
     }catch(e){
      if(valid())fieldsStatus.textContent=e.message;
     }finally{
      if(valid())button.disabled=!editable;
     }
    });
   }

   root.hidden=!isOperator||(!fields.length&&!metaHTML&&!hasAsset);
   form.innerHTML=fields.map(f=>{const value=data.values?.[f.id];let control;
    if(f.type==='member'||f.type==='unit'){const entries=f.type==='member'?members:units;control=`<select><option value="">Не выбрано</option>${entries.map(item=>`<option value="${esc(item.id)}" ${value===item.id?'selected':''}>${esc(item.name)}</option>`).join('')}${value&&!entries.some(item=>item.id===value)?`<option value="${esc(value)}" selected>Сохранённая ссылка</option>`:''}</select>`;}
    else if(f.type==='boolean')control=`<input type="checkbox" ${value===true?'checked':''}>`;
    else if(['select','multi','attachment'].includes(f.type)){const options=f.type==='attachment'?attachments.map(a=>[a.id,a.filename]):(f.options||[]).map(v=>[v,v]);control=`<select ${f.type==='multi'?'multiple':''}>${f.type==='multi'?'':'<option value="">Не выбрано</option>'}${options.map(([id,label])=>`<option value="${esc(id)}" ${(Array.isArray(value)?value.includes(id):value===id)?'selected':''}>${esc(label)}</option>`).join('')}</select>`;}
    else control=`<input type="${f.type==='number'?'number':f.type==='date'?'date':'text'}" ${f.type==='number'?'step="any"':''} value="${esc(value)}" maxlength="4000">`;
    return `<label data-field="${esc(f.id)}">${esc(f.label)}${f.required?' *':''}${control}</label>`;
   }).join('')+(fields.length?'<button type="submit" class="primary-button">Сохранить поля</button>':'');

   const controls=new Map([...form.querySelectorAll('[data-field]')].map(row=>[row.dataset.field,row]));
   const valueOf=f=>{const el=controls.get(f.id).querySelector('input,select');return f.type==='boolean'?el.checked:f.type==='multi'?[...el.selectedOptions].map(o=>o.value):f.type==='number'&&el.value!==''?Number(el.value):el.value;};
   const visibility=()=>{for(const f of fields){const row=controls.get(f.id),control=row.querySelector('input,select'),parent=fields.find(x=>x.id===f.show_when);row.hidden=Boolean(parent&&String(valueOf(parent))!==f.equals);control.required=f.required&&!row.hidden&&f.type!=='boolean';control.disabled=closed||row.hidden;}};
   form.addEventListener('input',visibility);
   visibility();
   if(closed)form.querySelectorAll('button').forEach(b=>{b.disabled=true;});
   form.addEventListener('submit',async event=>{
    event.preventDefault();
    const button=form.querySelector('button[type="submit"]');
    if(!button||button.disabled)return;
    button.disabled=true;
    const values={};
    for(const f of fields){
     if(controls.get(f.id).hidden)continue;
     const value=valueOf(f);
     if(value!==''&&(!Array.isArray(value)||value.length))values[f.id]=value;
    }
    try{
     const result=await api().request(`/api/tickets/${ticketId}/fields`,{method:'PUT',body:JSON.stringify({revision,form_revision:schema.revision,values})});
     if(valid()){revision=result.revision;fieldsStatus.textContent='Поля сохранены';}
    }catch(e){
     if(valid())fieldsStatus.textContent=e.message;
    }finally{
     if(valid())button.disabled=false;
    }
   });
   if(closed)status.textContent='Закрытый тикет доступен только для просмотра';
  }catch(e){
   if(valid())status.textContent=e.message;
  }
 }
 window.FlowOpsTicketFields={attach,cleanup};
})();
