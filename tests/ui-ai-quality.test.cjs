const test=require('node:test');
const assert=require('node:assert/strict');
const {readFileSync}=require('node:fs');
const {runInNewContext}=require('node:vm');
const source=readFileSync(require('node:path').join(__dirname,'../web/ai-quality.js'),'utf8');
function harness(request){
 const nodes=new Map();
 function element(tag){return {tag,children:[],events:{},append(...items){this.children.push(...items)},replaceChildren(){this.children=[]},addEventListener(name,fn){this.events[name]=fn}};}
 for(const id of ['load','export','list','status'])nodes.set('#ai-quality-'+id,element('div'));
 let generation=1;
 const window={FlowOpsSupport:{identity:()=> 'user',generation:()=>generation,role:()=> 'admin',request,notify(){}}};
 runInNewContext(source,{window,document:{readyState:'complete',querySelector:id=>nodes.get(id),createElement:element,createTextNode:text=>({textContent:text})}});
 return {nodes,window,changeUser(){generation++}};
}
test('quality feedback ignores responses after session clear',async()=>{
 let complete;const h=harness(()=>new Promise(resolve=>complete=resolve));
 const pending=h.nodes.get('#ai-quality-load').events.click();h.changeUser();h.window.FlowOpsAIQuality.clear();
 complete({items:[{ticket_id:1,ratings:[]}],limit:100});await pending;
 assert.equal(h.nodes.get('#ai-quality-list').children.length,0);
 assert.equal(h.nodes.get('#ai-quality-status').textContent,'');
});
test('quality feedback has a useful empty state',async()=>{
 const h=harness(async()=>({items:[],limit:100}));await h.nodes.get('#ai-quality-load').events.click();
 assert.match(h.nodes.get('#ai-quality-status').textContent,/пока нет/);
 assert.equal(h.nodes.get('#ai-quality-load').disabled,false);
});
