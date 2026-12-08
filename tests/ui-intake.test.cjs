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
 for(const id of ['intake-panel','intake-fields','intake-title'])elements.set('#'+id,element('div'));
 elements.get('#intake-panel').hidden=true;
 elements.set('#ticket-form .primary-button span',{textContent:''});
 let request;
 const context={crypto:webcrypto,state:{pendingTicket:null},document:{createElement:element},$:(selector)=>elements.get(selector),$$:()=>inputs,escapeHTML:text=>text,api:async(path,options)=>{request=JSON.parse(options.body);return {title:'Помощь в аудитории',ready:false,fields:[{key:'location',label:'Где нужна помощь?',hint:'Корпус и аудитория'},{key:'tried',label:'Что уже проверили?',hint:'Проверки'}]}}};
 const begin=source.indexOf('  let intakeEpoch'),end=source.indexOf('\n  async function submitTicket',begin);
 runInNewContext(source.slice(begin,end)+'\nthis.preview=previewIntake;this.reset=resetIntake;this.prepare=prepareTicketRequest;this.details=()=>intakeDetails;',context);
 return {context,elements,inputs,get request(){return request}};
}
test('ordinary submission preserves answered clarifications and skips empty fields',async()=>{
 const h=harness();assert.equal(await h.context.preview('Проектор'),false);
 assert.equal(h.inputs.length,2);assert.equal(h.elements.get('#intake-panel').hidden,false);
 h.inputs[0].value='Корпус А, аудитория 313';
 assert.equal(await h.context.preview('Проектор'),true);
 assert.equal(h.inputs.length,2);assert.equal(h.inputs[0].value,'Корпус А, аудитория 313');
 assert.equal(h.context.details().location,'Корпус А, аудитория 313');assert.equal(h.context.details().skip,true);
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
