const test=require('node:test');
const assert=require('node:assert/strict');
const {readFileSync}=require('node:fs');
const {runInNewContext}=require('node:vm');
const source=readFileSync(require('node:path').join(__dirname,'../web/dialogue.js'),'utf8');
const open=source.slice(source.indexOf('  function open(id,'),source.indexOf('  async function load('));
test('employee refresh cannot mount a second dialogue on operator ticket page',()=>{
 for(const role of ['admin','operator']){
  let mounted=false;
  const context={api:()=>({identity:()=> 'user',role:()=>role}),document:{querySelector:()=>({})},mount:()=>{mounted=true;throw Error('wrong dialogue mounted');}};
  runInNewContext(open+';open(48,false);',context);
  assert.equal(mounted,false);
 }
});
