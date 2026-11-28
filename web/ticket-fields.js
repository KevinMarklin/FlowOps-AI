(() => {
 'use strict';
 const api=()=>window.FlowOpsSupport;
 const owner=()=>`${api()?.generation()}:${api()?.identity()}`;
 const esc=v=>String(v??'').replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
 async function attach(container,ticket){
  const root=document.createElement('section');root.className='panel builder-block';root.hidden=true;root.innerHTML='<h2>Дополнительные данные</h2><form data-fields></form>';container.append(root);
  const closed=['closed','auto_resolved'].includes(ticket.status);
  const widget=document.createElement('div');widget.className='ticket-attachments';
  widget.innerHTML=`<div class="attachment-toolbar"><button type="button" class="attachment-clip secondary-button" aria-label="Прикрепить файл" title="Прикрепить PDF, PNG, JPEG или текст до 5 МБ" ${closed?'hidden':''}><svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" aria-hidden="true"><path d="m8 12 7-7a4 4 0 0 1 6 6L10 22a6 6 0 0 1-8-8L13 3a2 2 0 0 1 3 3L5 17" transform="translate(1 -1) scale(.9)"/></svg></button><span class="field-help">${closed?'Вложения':'PDF, PNG, JPEG или текст · до 5 МБ'}</span></div><input data-upload type="file" accept="application/pdf,image/png,image/jpeg,text/plain" hidden><ul data-files hidden></ul><p data-status role="status"></p>`;
  const composer=container.querySelector('.reply-composer')||container.querySelector('[data-dialogue-form]');
  if(composer&&!closed){const send=composer.querySelector('[data-action="reply"],button[type="submit"]');composer.insertBefore(widget,send);}
  else { const target=container.querySelector('.ticket-card')||container;target.append(widget); }
  const identity=owner(),valid=()=>identity===owner()&&root.isConnected&&widget.isConnected,status=widget.querySelector('[data-status]'),form=root.querySelector('[data-fields]');let revision=0,definition,attachments=[];
  widget.querySelector('[data-upload]').disabled=closed;
  widget.querySelector('.attachment-clip').onclick=()=>widget.querySelector('[data-upload]').click();
  if(composer&&!closed){const input=composer.querySelector('textarea');if(input){const wrap=document.createElement('span');wrap.className='reply-input-wrap';input.before(wrap);wrap.append(input,widget.querySelector('.attachment-clip'));}}

  const files=()=>{widget.querySelector('[data-files]').innerHTML=attachments.map(f=>`<li><a href="/api/tickets/${ticket.id}/attachments/${encodeURIComponent(f.id)}" download>${esc(f.filename)}</a> · ${Math.ceil(f.size/1024)} КБ</li>`).join('')||'';widget.querySelector('[data-files]').hidden=attachments.length===0;};
  try{
   const [globalSchema,data,list,directory]=await Promise.all([api().request('/api/v1/organization/ticket-form'),api().request(`/api/tickets/${ticket.id}/fields`),api().request(`/api/tickets/${ticket.id}/attachments`),api().request('/api/v1/organization/directory')]);if(!valid())return;
   const schema=data.form||globalSchema;root.hidden=!schema.fields.length;definition=schema;revision=data.revision;attachments=list;files();
   form.innerHTML=schema.fields.map(f=>{const value=data.values?.[f.id];let control;
    if(f.type==='member'||f.type==='unit'){const entries=f.type==='member'?directory.members:directory.units;control=`<select><option value="">Не выбрано</option>${entries.map(item=>`<option value="${esc(item.id)}" ${value===item.id?'selected':''}>${esc(item.name)}</option>`).join('')}${value&&!entries.some(item=>item.id===value)?`<option value="${esc(value)}" selected>Сохранённая ссылка</option>`:''}</select>`;}
    else if(f.type==='boolean')control=`<input type="checkbox" ${value===true?'checked':''}>`;
    else if(['select','multi','attachment'].includes(f.type)){const options=f.type==='attachment'?attachments.map(a=>[a.id,a.filename]):(f.options||[]).map(v=>[v,v]);control=`<select ${f.type==='multi'?'multiple':''}>${f.type==='multi'?'':'<option value="">Не выбрано</option>'}${options.map(([id,label])=>`<option value="${esc(id)}" ${(Array.isArray(value)?value.includes(id):value===id)?'selected':''}>${esc(label)}</option>`).join('')}</select>`;}
    else control=`<input type="${f.type==='number'?'number':f.type==='date'?'date':'text'}" ${f.type==='number'?'step="any"':''} value="${esc(value)}" maxlength="4000">`;
    return `<label data-field="${esc(f.id)}">${esc(f.label)}${f.required?' *':''}${control}</label>`;
   }).join('')+(schema.fields.length?'<button type="submit" class="primary-button">Сохранить поля</button>':'<p>Дополнительные поля не настроены.</p>');
   const controls=new Map([...form.querySelectorAll('[data-field]')].map(row=>[row.dataset.field,row]));
   const valueOf=f=>{const el=controls.get(f.id).querySelector('input,select');return f.type==='boolean'?el.checked:f.type==='multi'?[...el.selectedOptions].map(o=>o.value):f.type==='number'&&el.value!==''?Number(el.value):el.value;};
   const visibility=()=>{for(const f of schema.fields){const row=controls.get(f.id),control=row.querySelector('input,select'),parent=schema.fields.find(x=>x.id===f.show_when);row.hidden=Boolean(parent&&String(valueOf(parent))!==f.equals);control.required=f.required&&!row.hidden&&f.type!=='boolean';control.disabled=closed||row.hidden;}};
   form.addEventListener('input',visibility);visibility();if(closed)form.querySelectorAll('button').forEach(b=>b.disabled=true);
   form.onsubmit=async event=>{event.preventDefault();const button=form.querySelector('button');if(button.disabled)return;button.disabled=true;const values={};for(const f of schema.fields){if(controls.get(f.id).hidden)continue;const value=valueOf(f);if(value!==''&&(!Array.isArray(value)||value.length))values[f.id]=value;}
    try{const result=await api().request(`/api/tickets/${ticket.id}/fields`,{method:'PUT',body:JSON.stringify({revision,form_revision:schema.revision,values})});if(valid()){revision=result.revision;status.textContent='Поля сохранены';}}catch(e){if(valid())status.textContent=e.message;}finally{if(valid())button.disabled=false;}
   };status.textContent=closed?'Закрытый тикет доступен только для просмотра':'';
  }catch(e){if(valid())status.textContent=e.message;}
  widget.querySelector('[data-upload]').onchange=async event=>{const input=event.target,file=input.files?.[0];if(!file||input.disabled)return;if(file.size>5*1024*1024){status.textContent='Файл больше 5 МБ';input.value='';return;}input.disabled=true;
   try{await api().request(`/api/tickets/${ticket.id}/attachments`,{method:'POST',headers:{'Content-Type':'application/octet-stream','X-Filename':encodeURIComponent(file.name)},body:file});if(!valid())return;attachments=await api().request(`/api/tickets/${ticket.id}/attachments`);if(valid()){files();for(const field of definition?.fields||[]){if(field.type!=='attachment')continue;const row=[...form.querySelectorAll('[data-field]')].find(r=>r.dataset.field===field.id),select=row?.querySelector('select');if(!select)continue;const previous=select.value;select.innerHTML='<option value="">Не выбрано</option>'+attachments.map(a=>`<option value="${esc(a.id)}">${esc(a.filename)}</option>`).join('');select.value=previous;}status.textContent='Вложение сохранено';}}catch(e){if(valid())status.textContent=e.message;}finally{if(valid()){input.disabled=closed;input.value='';}}
  };
 }
 window.FlowOpsTicketFields={attach};
})();
