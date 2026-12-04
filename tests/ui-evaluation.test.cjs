const test=require('node:test');
const assert=require('node:assert/strict');
const {readFileSync}=require('node:fs');
const {runInNewContext}=require('node:vm');
const source=readFileSync(require('node:path').join(__dirname,'../web/evaluation.js'),'utf8');
function harness(request){
 const nodes=new Map();
 function element(){return {children:[],events:{},value:'',textContent:'',hidden:false,append(...x){this.children.push(...x)},replaceChildren(){this.children=[]},reset(){},addEventListener(key,fn){this.events[key]=fn}};}
 const document={readyState:'complete',hidden:false,querySelector:id=>{if(!nodes.has(id))nodes.set(id,element());return nodes.get(id)},addEventListener(){},createElement:element};
 let generation=1;
 const window={FlowOpsSupport:{identity:()=> 'owner',generation:()=>generation,role:()=> 'admin',request}};
 runInNewContext(source,{window,document,clearTimeout(){},setTimeout(){},crypto:{randomUUID:()=> 'id'}});
 return {nodes,window,changeUser(){generation++}};
}
test('evaluation ignores history response after account switch',async()=>{
 let complete;const h=harness(()=>new Promise(resolve=>complete=resolve));
 const pending=h.window.FlowOpsEvaluation.refresh();h.nodes.set('#evaluation-baseline',{innerHTML:'<option>private-run</option>'});h.changeUser();h.window.FlowOpsEvaluation.clear();complete({items:[]});await pending;
 assert.equal(h.nodes.get('#evaluation-history').textContent,'');
 assert.doesNotMatch(h.nodes.get('#evaluation-baseline').innerHTML,/private-run/);
});
test('evaluation history has an empty state and recovers from loading error',async()=>{
 let calls=0;const h=harness(async()=>{if(++calls===1)throw Error('Temporary error');return {items:[]}});
 await h.window.FlowOpsEvaluation.refresh();assert.equal(h.nodes.get('#evaluation-status').textContent,'Temporary error');
 await h.window.FlowOpsEvaluation.refresh();assert.match(h.nodes.get('#evaluation-history').textContent,/Прогонов пока нет/);
});
