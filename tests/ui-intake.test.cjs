const {readFileSync}=require('node:fs');
const {resolve}=require('node:path');
const {runInNewContext}=require('node:vm');
const {webcrypto}=require('node:crypto');
const test=require('node:test');
const assert=require('node:assert/strict');
const source=readFileSync(resolve(__dirname,'../web/app.js'),'utf8');
function harness(){
 const elements=new Map();
 const inputs=[];
 function element(tag){return {tag,children:[],value:'',dataset:{},addEventListener(){},setAttribute(){},focus(){this.focused=true},append(...items){this.children.push(...items);for(const item of items){if(item.id)elements.set('#'+item.id,item);if(item.tag==='input')inputs.push(item)}},replaceChildren(){this.children=[];inputs.length=0}};}
 for(const id of ['intake-panel','intake-fields','intake-title','intake-skip'])elements.set('#'+id,element('div'));
 elements.get('#intake-panel').hidden=true;
 elements.get('#intake-skip').hidden=true;
 elements.set('#ticket-form .primary-button span',{textContent:''});
 let request;
 const context={crypto:webcrypto,state:{pendingTicket:null},document:{createElement:element},$:(selector)=>elements.get(selector),$$:()=>inputs,escapeHTML:text=>text,api:async(path,options)=>{request=JSON.parse(options.body);return {title:'Помощь в аудитории',ready:false,fields:[{key:'location',label:'Где нужна помощь?',hint:'Корпус и аудитория'},{key:'tried',label:'Что уже проверили?',hint:'Проверки'}]}}};
 const begin=source.indexOf('  let intakeEpoch'),end=source.indexOf('\n  async function submitTicket',begin);
 runInNewContext(source.slice(begin,end)+'\nthis.preview=previewIntake;this.reset=resetIntake;this.prepare=prepareTicketRequest;this.details=()=>intakeDetails;',context);
 return {context,elements,inputs,get request(){return request}};
}
test('ordinary submission preserves answered clarifications and skips empty fields',async()=>{
 const h=harness();assert.equal(h.elements.get('#intake-skip').hidden,true);
 assert.equal(await h.context.preview('Проектор'),false);
 assert.equal(h.inputs.length,2);assert.equal(h.elements.get('#intake-panel').hidden,false);
 assert.equal(h.elements.get('#intake-skip').hidden,false);
 h.inputs[0].value='Корпус А, аудитория 313';
 assert.equal(await h.context.preview('Проектор'),true);
 assert.equal(h.inputs.length,2);assert.equal(h.inputs[0].value,'Корпус А, аудитория 313');
 assert.equal(h.context.details().location,'Корпус А, аудитория 313');assert.equal(h.context.details().skip,true);
 h.context.reset();
 assert.equal(h.elements.get('#intake-panel').hidden,true);
 assert.equal(h.elements.get('#intake-skip').hidden,true);
});
test('editing or clearing request ignores stale clarification responses',async()=>{
 const h=harness();let finish;
 h.context.api=()=>new Promise(resolve=>finish=resolve);
 const pending=h.context.preview('Проектор');h.context.reset();finish({title:'Old',ready:true,fields:[]});
 assert.equal(await pending,false);assert.equal(h.elements.get('#intake-panel').hidden,true);assert.equal(h.inputs.length,0);
});
test('changed clarification values get a new idempotency key',()=>{
 const h=harness();const a=h.context.prepare('user@example.org','Проектор',{location:'А'});
 assert.equal(a.key,h.context.prepare('user@example.org','Проектор',{location:'А'}).key);
 assert.notEqual(a.key,h.context.prepare('user@example.org','Проектор',{location:'Б'}).key);
});
function submitHarness() {
 const user = {id:'employee-a'};
 const state = {user, pendingTicket:null};
 const controls = [{disabled:false},{disabled:false}];
 const problem = {value:'Проектор'};
 const button = {disabled:false};
 const errorBox = {hidden:true,textContent:''};
 const progress = {hidden:true,textContent:''};
 const form = {setAttribute(){},removeAttribute(){},querySelectorAll(){return controls}};
 const rendered=[],messages=[];
 let resolveRequest,rejectRequest;
 const context = {state,sessionGeneration:0,intakeDetails:{},previewIntake:async()=>true,resetIntake(){},prepareTicketRequest:()=>({key:'synthetic',body:'{}'}),api:()=>new Promise((resolve,reject)=>{resolveRequest=resolve;rejectRequest=reject}),navigateTicket:id=>rendered.push(id),loadHistory:async()=>{},toast:text=>messages.push(text),$:(selector)=>({'#problem':problem,'#email':{value:'user@example.org'},'.primary-button':button,'#ticket-error':errorBox,'#ticket-progress':progress}[selector]||null)};
 const begin=source.indexOf('  async function submitTicket('),end=source.indexOf('\n  async function loadOperator',begin);
 runInNewContext(source.slice(begin,end)+'\nthis.submit=submitTicket;',context);
 return {context,state,controls,problem,button,errorBox,progress,form,rendered,messages,resolve(value){resolveRequest(value)},reject(error){rejectRequest(error)}};
}
for(const failed of [false,true]) test(`late ${failed?'failure':'success'} cannot change another account's form`,async()=>{
 const h=submitHarness();
 const pending=h.context.submit({preventDefault(){},currentTarget:h.form});
 await new Promise(resolve=>setImmediate(resolve));
 assert.ok(h.controls.every(field=>field.disabled));
 h.state.user={id:'employee-b'};
 h.problem.value='New account draft';
 h.errorBox.textContent='New account state';
 h.button.disabled=false;
 if(failed)h.reject(new Error('Old connection failed'));else h.resolve({id:42});
 await pending;
 assert.equal(h.problem.value,'New account draft');
 assert.equal(h.errorBox.textContent,'New account state');
 assert.equal(h.errorBox.hidden,true);
 assert.equal(h.button.disabled,false);
 assert.equal(h.rendered.length,0);
 assert.equal(h.messages.length,0);
});
test('ordinary profile refresh keeps an in-flight submission attached to its session',async()=>{
 const h=submitHarness();
 const pending=h.context.submit({preventDefault(){},currentTarget:h.form});
 await new Promise(resolve=>setImmediate(resolve));
 h.state.user={...h.state.user};
 h.resolve({id:42});await pending;
 assert.deepEqual(h.rendered,[42]);
 assert.equal(h.problem.value,'');
 assert.equal(h.button.disabled,false);
 assert.ok(h.controls.every(field=>!field.disabled));
});
test('relogin as the same member still invalidates the old submission',async()=>{
 const h=submitHarness();
 const pending=h.context.submit({preventDefault(){},currentTarget:h.form});
 await new Promise(resolve=>setImmediate(resolve));
 h.context.sessionGeneration++;
 h.problem.value='New login draft';h.button.disabled=false;
 h.resolve({id:42});await pending;
 assert.equal(h.rendered.length,0);
 assert.equal(h.problem.value,'New login draft');
});

test('model questions preserve their text and answers across contextual rounds',async()=>{
 const h=harness();const sent=[];
 const first={key:'ai_aaaaaaaaaaaaaaaa',label:'Какой период нужен для отчёта?',hint:'Укажите даты'};
 const second={key:'ai_bbbbbbbbbbbbbbbb',label:'В каком формате подготовить файл?',hint:'Предпочтительный формат'};
 h.context.api=async(path,options)=>{
  const request=JSON.parse(options.body);sent.push(request);
  const answers=request.details.answers || [];
  return {title:'Уточним детали',ready:answers.length===2,fields:answers.length===0?[first]:answers.length===1?[second]:[]};
 };
 assert.equal(await h.context.preview('Нужен отчёт о выдачах'),false);
 assert.equal(h.inputs[0].placeholder,'Ваш ответ');
 h.inputs[0].value='Ноябрь';
 assert.equal(await h.context.preview('Нужен отчёт о выдачах'),false);
 assert.deepEqual(sent[1].details.answers,[{key:first.key,question:first.label,answer:'Ноябрь'}]);
 assert.equal(h.inputs.length,2);assert.equal(h.inputs[1].focused,true);
 h.inputs[1].value='XLSX';
 assert.equal(await h.context.preview('Нужен отчёт о выдачах'),true);
 assert.deepEqual(sent[2].details.answers,[{key:first.key,question:first.label,answer:'Ноябрь'},{key:second.key,question:second.label,answer:'XLSX'}]);
 assert.equal(Object.hasOwn(sent[2].details,first.key),false);
 h.inputs[0].value='';
 await h.context.preview('Нужен отчёт о выдачах');
 assert.equal(sent.length,3);
 assert.equal(h.context.details().answers.some(item=>item.key===first.key),false);
 assert.equal(h.context.details().skip,true);
});

test('all clarification fields may be left blank on ordinary submission',async()=>{
 const h=harness();
 assert.equal(await h.context.preview('Проектор'),false);
 assert.equal(await h.context.preview('Проектор'),true);
 assert.equal(h.context.details().skip,true);
 assert.equal(h.inputs.every(input=>!input.value),true);
});

test('skip-clarifications button markup, responsive styles, and help entry are configured',()=>{
 const indexHtml=readFileSync(resolve(__dirname,'../web/index.html'),'utf8');
 const studioCss=readFileSync(resolve(__dirname,'../web/studio.css'),'utf8');
 const helpData=readFileSync(resolve(__dirname,'../web/function-help-data.js'),'utf8');
 assert.match(indexHtml,/<div class="ticket-submit-actions"><button class="primary-button" type="submit"><span>Продолжить<\/span><\/button><button id="intake-skip" type="button" class="secondary-button" hidden>Отправить без уточнений<\/button><\/div>/);
 assert.match(studioCss,/\.ticket-submit-actions\s*\{[^}]*display:\s*flex;[^}]*flex-wrap:\s*wrap/);
 assert.match(studioCss,/\.ticket-submit-actions\s+#intake-skip\[hidden\]/);
 assert.match(studioCss,/@media\s*\(max-width:\s*600px\)\s*\{[\s\S]*?\.ticket-submit-actions\s*>\s*#intake-skip/);
 assert.match(source,/on\(\$\('#intake-skip'\),\s*'click',\s*submitTicketWithoutClarifications\)/);
 assert.match(helpData,/'intake-skip':/);
});

test('skip-clarifications button appears with clarifications, disables buttons, skips preview, and resets form',async()=>{
 const elements=new Map();
 const inputs=[];
 function element(tag){
  return {
   tag,
   children:[],
   value:'',
   hidden:false,
   disabled:false,
   textContent:'',
   dataset:{},
   attributes:{},
   addEventListener(){},
   setAttribute(k,v){this.attributes[k]=String(v);},
   removeAttribute(k){delete this.attributes[k];},
   focus(){this.focused=true;},
   append(...items){
    this.children.push(...items);
    for(const item of items){
     if(item.id)elements.set('#'+item.id,item);
     if(item.tag==='input')inputs.push(item);
    }
   },
   replaceChildren(){this.children=[];inputs.length=0;},
   querySelectorAll(sel){
    if(sel.includes('#intake-fields input')){
     const list=[...inputs];
     if(sel.includes('#intake-skip'))list.push(skipButton);
     return list;
    }
    return [];
   }
  };
 }
 const panel=element('section'); panel.hidden=true;
 const fields=element('div');
 const title=element('h3');
 const email=element('input'); email.value='user@example.org';
 const problem=element('textarea'); problem.value='Не работает проектор';
 const primaryLabel={textContent:'Продолжить'};
 const primaryButton=element('button');
 const skipButton=element('button'); skipButton.id='intake-skip'; skipButton.hidden=true;
 const errorBox=element('p'); errorBox.hidden=true;
 const progress=element('p'); progress.hidden=true;
 const form=element('form');
 form.reportValidity=()=>true;

 elements.set('#intake-panel',panel);
 elements.set('#intake-fields',fields);
 elements.set('#intake-title',title);
 elements.set('#intake-skip',skipButton);
 elements.set('#email',email);
 elements.set('#problem',problem);
 elements.set('#ticket-form',form);
 elements.set('#ticket-form .primary-button span',primaryLabel);
 elements.set('#ticket-error',errorBox);
 elements.set('#ticket-progress',progress);

 const selectorFn=(selector,root)=>{
  if(selector==='span'&&root===primaryButton)return primaryLabel;
  if(selector==='.primary-button')return primaryButton;
  return elements.get(selector)||null;
 };

 const apiCalls=[];
 let resolveCreate;
 const context={
  crypto:webcrypto,
  sessionGeneration:0,
  state:{user:{id:'employee-1',role:'employee'},pendingTicket:null,tickets:[],currentTicketId:null,historyBefore:0},
  window:{
   FlowOpsIntakeFields:{payload:async()=>({category:'it-access',fields:{}})},
   FlowOpsOperations:{intakeContext:async()=>({})}
  },
  document:{createElement:element},
  $:selectorFn,
  $$:()=>inputs,
  escapeHTML:text=>text,
  navigateTicket(){},
  loadHistory:async()=>{},
  toast(){},
  api:async(path,options)=>{
   const body=JSON.parse(options.body);
   apiCalls.push({path,body});
   if(path==='/api/v1/intake/preview'){
    return {title:'Уточним детали обращения',ready:false,fields:[{key:'ai_1111222233334444',label:'Где вы находитесь?',hint:'Корпус и аудитория'}]};
   }
   if(path==='/api/tickets'){
    return new Promise(resolve=>{resolveCreate=resolve;});
   }
   throw new Error('unexpected path '+path);
  }
 };

 const begin=source.indexOf('  let intakeEpoch'),end=source.indexOf('\n  async function loadOperator',begin);
 runInNewContext(source.slice(begin,end)+'\nthis.submit=submitTicket;\nthis.submitSkip=submitTicketWithoutClarifications;',context);

 assert.equal(skipButton.hidden,true);
 await context.submit({preventDefault(){},currentTarget:form});
 assert.equal(apiCalls.length,1);
 assert.equal(apiCalls[0].path,'/api/v1/intake/preview');
 assert.equal(panel.hidden,false);
 assert.equal(skipButton.hidden,false);
 assert.equal(primaryLabel.textContent,'Отправить обращение');
 assert.equal(inputs.length,1);

 inputs[0].value='Черновик ответа, который нужно пропустить';
 const pendingSkip=context.submitSkip();
 await new Promise(resolve=>setImmediate(resolve));
 assert.equal(primaryButton.disabled,true);
 assert.equal(skipButton.disabled,true);
 context.submitSkip();

 assert.equal(apiCalls.length,2);
 assert.equal(apiCalls[1].path,'/api/tickets');
 assert.equal(apiCalls[1].body.raw_text,'Не работает проектор');
 assert.equal(apiCalls[1].body.category,'it-access');
 assert.deepEqual(apiCalls[1].body.intake,{skip:true});

 resolveCreate({id:101});
 await pendingSkip;
 assert.equal(problem.value,'');
 assert.equal(panel.hidden,true);
 assert.equal(skipButton.hidden,true);
 assert.equal(inputs.length,0);
 assert.equal(primaryLabel.textContent,'Продолжить');
 assert.equal(primaryButton.disabled,false);
 assert.equal(skipButton.disabled,false);
});
