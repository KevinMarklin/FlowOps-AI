const test=require('node:test');
const assert=require('node:assert/strict');
const {readFileSync}=require('node:fs');
const {runInNewContext}=require('node:vm');
const source=readFileSync(require('node:path').join(__dirname,'../web/shadow.js'),'utf8');
function harness(request){
 const nodes=new Map();const element=()=>({value:'',children:[],textContent:'',innerHTML:'',hidden:false,events:{},append(...x){this.children.push(...x)},replaceChildren(){this.children=[];this.innerHTML='';this.textContent=''},reset(){},querySelector(){return this.openItem||null},querySelectorAll(){return []},addEventListener(key,fn){this.events[key]=fn}});
 const document={readyState:'complete',hidden:false,activeElement:null,querySelector:id=>{if(!nodes.has(id))nodes.set(id,element());return nodes.get(id)},createElement:element,addEventListener(){}};
 let generation=1;const window={FlowOpsSupport:{identity:()=> 'owner',generation:()=>generation,role:()=> 'admin',request}};
 class FormData{*[Symbol.iterator](){yield ['days','30'];}}
 runInNewContext(source,{window,document,FormData,URLSearchParams,crypto:{randomUUID:()=> '123456789'},clearTimeout(){},setTimeout(){}});
 return {nodes,window,changeUser(){generation++}};
}
test('shadow ignores pending responses after account switch',async()=>{
 const completions=[];const h=harness(()=>new Promise(resolve=>completions.push(resolve)));
 const pending=h.window.FlowOpsShadow.refresh();h.changeUser();h.window.FlowOpsShadow.clear();completions.forEach(done=>done({}));await pending;
 assert.equal(h.nodes.get('#shadow-items').children.length,0);assert.equal(h.nodes.get('#shadow-mode-status').textContent,'');
});
test('shadow starts disabled and never invents reviewed accuracy',async()=>{
 const metric={percent:null,matched:0,reviewed:0};
 const report={sample_size:0,summary:{count:0,reviewed:0,department:metric,priority:metric,answer:metric,proposed_answers:0,accepted_answers:0},states:{},modes:{},usage:{requests:0,usage_reported_requests:0,input_tokens:0,output_tokens:0},potential_hours:null,potential_value:null,estimated_model_cost:0};
 const h=harness(async path=>path.endsWith('/settings')?{config:{enabled:false,sample_percent:100,daily_limit:100},revision:0,analyses_today:0,pending:0}:path.includes('/items?')?{items:[],has_more:false}:{report,note:'Прогноз не является экономией'});
 await h.window.FlowOpsShadow.refresh();
 assert.equal(h.nodes.get('#shadow-import').disabled,true);assert.match(h.nodes.get('#shadow-report').innerHTML,/нет проверенных решений/);assert.match(h.nodes.get('#shadow-mode-status').textContent,/выключен/);
 const root=h.nodes.get('#shadow-items');root.openItem={};root.textContent='Открытая проверка';
 await h.window.FlowOpsShadow.refresh();assert.equal(root.textContent,'Открытая проверка');
 await h.nodes.get('#shadow-filters').events.change();
 // The event starts an asynchronous refresh; flush its resolved requests.
 await new Promise(resolve=>setImmediate(resolve));
 assert.match(root.textContent,/Наблюдений пока нет/);
});
