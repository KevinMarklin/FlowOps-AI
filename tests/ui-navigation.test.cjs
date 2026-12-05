const test=require('node:test');
const assert=require('node:assert/strict');
const fs=require('node:fs');
const vm=require('node:vm');

function harness(){
 const events={},classes=new Set(),attributes={};let focused='',observed;
 const heading={focus(){focused='heading'}};
 const tab={childNodes:[{textContent:'Очередь обращений '}],focus(){focused='current'}};
 const label={textContent:''};
 const toggle={setAttribute(k,v){attributes[k]=v},querySelector(){return label},addEventListener(k,v){events['toggle:'+k]=v},focus(){focused='toggle'}};
 const nav={querySelector(){return tab},addEventListener(k,v){events['nav:'+k]=v}};
 const shell={classList:{add(x){classes.add(x)},remove(x){classes.delete(x)},contains(x){return classes.has(x)},toggle(x){if(classes.has(x)){classes.delete(x);return false}classes.add(x);return true}}};
 const document={readyState:'complete',querySelector:s=>({'main.shell':shell,'.tabs':nav,'#mobile-nav-toggle':toggle,'.view.active h1':heading}[s]),querySelectorAll:()=>[heading],addEventListener(k,v){events['document:'+k]=v}};
 vm.runInNewContext(fs.readFileSync(require.resolve('../web/navigation.js'),'utf8'),{document,innerWidth:390,MutationObserver:class{constructor(fn){observed=fn}observe(){}}});
 return {events,classes,attributes,label,heading,tab,observe:()=>observed(),focus:()=>focused};
}
test('mobile section menu opens current page, Escape returns focus and selection focuses content',()=>{
 const h=harness();assert.equal(h.label.textContent,'Разделы: Очередь обращений');
 h.events['toggle:click']();assert.equal(h.attributes['aria-expanded'],'true');assert.equal(h.focus(),'current');
 let prevented=false;h.events['document:keydown']({key:'Escape',preventDefault(){prevented=true}});
 assert.equal(h.attributes['aria-expanded'],'false');assert.equal(h.focus(),'toggle');assert(prevented);
 h.events['toggle:click']();h.events['nav:click']({target:{closest:()=>h.tab}});
 assert.equal(h.attributes['aria-expanded'],'false');assert.equal(h.focus(),'heading');assert.equal(h.heading.tabIndex,-1);
 h.tab.childNodes[0].textContent='Отчёты';h.observe();assert.equal(h.label.textContent,'Разделы: Отчёты');
});
