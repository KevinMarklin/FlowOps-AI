const test=require('node:test'),assert=require('node:assert/strict'),fs=require('node:fs'),vm=require('node:vm');
const source=fs.readFileSync(require.resolve('../web/dashboards.js'),'utf8');
const start=source.indexOf(' function lineChart('),end=source.indexOf(' function chart(',start);
const esc=x=>String(x).replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
const context={esc,dims:{day:'Дни',department:'Подразделения'}};
vm.runInNewContext(source.slice(start,end)+';this.render=lineChart',context);
test('time chart labels both axes, starts count scale at zero and respects date gaps',()=>{
 const html=context.render([{key:'2026-12-05',value:4},{key:'2026-12-01',value:1},{key:'2026-12-02',value:2}],{dimension:'day',measure:'total'});
 assert.match(html,/>Обращения, шт\.</);assert.match(html,/>Дата</);assert.match(html,/>0<\/text>/);
 const points=html.match(/<polyline[^>]*points="([^"]+)"/)[1].split(' ').map(p=>p.split(',').map(Number));
 assert.equal(points.length,3);assert.equal(points[1][0]-points[0][0],(points[2][0]-points[0][0])/4);
 assert.match(html,/01\.12/);assert.match(html,/05\.12/);assert.doesNotMatch(html,/NaN|Infinity/);
});
test('one observation remains visible and external labels are escaped',()=>{
 const html=context.render([{key:'<script>',label:'<script>',value:1}],{dimension:'department',measure:'open'});
 assert.match(html,/cx="380"/);assert.match(html,/Активные обращения/);assert.doesNotMatch(html,/<script>|NaN|Infinity/);
});
