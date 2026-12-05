package web

import "testing"

// Exercise the dashboard against both kinds of Ollama quota and across a plan change.
func TestOllamaFrontendUnitsModelsAndHistory(t *testing.T) {
	source, err := frontendSource()
	if err != nil {
		t.Fatal(err)
	}
	script := `
const assert = require('node:assert/strict');
const nodes = {};
const document = {
  querySelector: () => null, querySelectorAll: () => [],
  getElementById: id => nodes[id] || null,
  addEventListener: () => {}, documentElement: {}, body: {classList:{toggle:()=>{}}}
};
const window = {addEventListener:()=>{}, location:{}, matchMedia:()=>({matches:false, addEventListener:()=>{}})};
const localStorage = {getItem:()=>null, setItem:()=>{}}; const sessionStorage=localStorage; const navigator={};
const getComputedStyle = () => ({getPropertyValue:()=>''});
` + string(source) + `
animateValue = (el, from, to, duration, format) => { el.textContent = format(to); };
const usd = {name:'monthly', format:'currency', used:1.25, limit:60, utilization:1.25/60*100};
const unknown = {name:'monthly', format:'currency', used:0.005, limit:0, limitUnknown:true, utilization:0};
const zero = {name:'monthly', format:'currency', used:0, limit:0, limitUnknown:false, utilizationUnknown:true, utilization:0};
const session = {name:'session', format:'percent', used:23.5, limit:100, utilization:23.5};
const weekly = {name:'weekly', format:'percent', used:70, limit:100, utilization:70};
assert.equal(ollamaCardLabel(usd), '$1.25 / $60.00');
assert.equal(ollamaCardLabel(unknown), '$0.005 used');
assert.equal(ollamaCardLabel(zero), '$0.00 / $0.00');
assert.equal(ollamaCardLabel(session), 'Utilization');
assert.equal(ollamaCardLabel({...session, cardPercent:76.5, cardLabel:'Remaining'}), 'Remaining');

const grid = nodes['quota-grid-ollama'] = {innerHTML:'', querySelector:()=>null, querySelectorAll:()=>[]};
renderOllamaQuotaCards([session, weekly], 'quota-grid-ollama');
assert.match(grid.innerHTML, /23\.5%/);
assert.match(grid.innerHTML, /70\.0%/);
assert.doesNotMatch(grid.innerHTML, /\$/);
renderOllamaQuotaCards([{...session, limit:0, limitUnknown:true}], 'quota-grid-ollama');
assert.match(grid.innerHTML, /23\.5%/, 'percent-only quota must not need a monetary cap');
renderOllamaQuotaCards([unknown], 'quota-grid-ollama');
assert.match(grid.innerHTML, /\$0\.005 used/);
assert.match(grid.innerHTML, />--<\/span>/, 'unknown monthly cap must not show a fabricated 0%');
renderOllamaQuotaCards([zero], 'quota-grid-ollama');
assert.match(grid.innerHTML, /\$0\.00 \/ \$0\.00/, 'known zero cap is not unknown');
assert.match(grid.innerHTML, />--<\/span>/, 'a zero cap has no computable percentage');
assert.doesNotMatch(grid.innerHTML, /aria-valuenow=/, 'unknown utilization is not an accessible zero');
assert.match(grid.innerHTML, /data-status="unknown"/);

function el() { return {textContent:'', innerHTML:'', style:{}, parentElement:{setAttribute:()=>{}}, classList:{toggle:()=>{}}, setAttribute:()=>{}, removeAttribute:()=>{}}; }
for (const id of ['progress','percent','fraction','status','reset','countdown']) nodes[id+'-ollama-session']=el();
updateOllamaCard({...session, cardPercent:76.5, cardLabel:'Remaining'});
assert.equal(nodes['percent-ollama-session'].textContent, '76.5%');
assert.equal(nodes['fraction-ollama-session'].textContent, 'Remaining');
updateOllamaCard({...session, used:45, utilization:45});
assert.equal(nodes['percent-ollama-session'].textContent, '45.0%');
assert.equal(nodes['fraction-ollama-session'].textContent, 'Utilization');

const bothSession=renderProviderKPIHTML(normalizeBothQuotas('ollama', {quotas:[session]}), 'ollama');
assert.match(bothSession, /23\.5%/);
assert.doesNotMatch(bothSession, /\$/);
const bothUsd=renderProviderKPIHTML(normalizeBothQuotas('ollama', {quotas:[usd]}), 'ollama');
assert.match(bothUsd, /\$1\.25 \/ \$60\.00/);
const bothUnknown=renderProviderKPIHTML(normalizeBothQuotas('ollama', {quotas:[unknown]}), 'ollama');
assert.match(bothUnknown, /\$0\.005 used/);
assert.match(bothUnknown, />--<\/span>/);
const bothZero=renderProviderKPIHTML(normalizeBothQuotas('ollama', {quotas:[zero]}), 'ollama');
assert.match(bothZero, /\$0\.00 \/ \$0\.00/);
assert.match(bothZero, />--<\/span>/);

const breakdown=nodes['models']={innerHTML:''};
const models=[{name:'<model>',requestCount:3,cost:0.005}];
renderOllamaModelBreakdown(models, 'models', '7d');
assert.match(breakdown.innerHTML, /Last 7 Days/);
assert.doesNotMatch(breakdown.innerHTML, /This Month|Extra/i);
assert.match(breakdown.innerHTML, /&lt;model&gt;/);
assert.match(breakdown.innerHTML, /\$0\.005/);
renderOllamaModelBreakdown(models, 'models');
assert.doesNotMatch(breakdown.innerHTML, /Month|7 Days/i, 'unknown historical interval must not be guessed');
renderOllamaModelBreakdown([{name:'legacy',requestCount:4}], 'models', '7d');
assert.doesNotMatch(breakdown.innerHTML, /ollama-model-cost|\$0/, 'missing model cost must stay absent');

const fields=providerSettingsConfig.ollama.fields;
const limitHint=fields.find(f=>f.id==='monthly_limit').hint;
const resetHint=fields.find(f=>f.id==='reset_day').hint;
assert.match(limitHint, /Ollama/i);
assert.match(limitHint, /session\/weekly/i);
assert.doesNotMatch(limitHint, /Pro \$60|derive from your plan/i);
assert.match(resetHint, /00:00 UTC/);
assert.match(resetHint, /session\/weekly/i);
assert.doesNotMatch(resetHint, /anniversary/i);

const history = [
  {capturedAt:'2026-01-01T00:00:00Z', quotas:[usd]},
  {capturedAt:'2026-01-01T00:01:00Z', quotas:[session, weekly]},
];
function checkHistory(datasets) {
  assert.deepEqual(datasets.map(d=>d.label), ['Session Usage', 'Weekly Usage', 'Monthly Included Usage']);
  assert.deepEqual(datasets[0].data.map(p=>p.y), [null, 23.5]);
  assert.deepEqual(datasets[1].data.map(p=>p.y), [null, 70]);
  assert.deepEqual(datasets[2].data.map(p=>p.y), [usd.utilization, null]);
}
(async()=>{
  checkHistory(buildProviderCardDatasets('ollama', history, '6h'));
  const zeroHistory = buildProviderCardDatasets('ollama', [{capturedAt:history[0].capturedAt,quotas:[zero]}], '6h');
  assert.equal(zeroHistory[0].data[0].y, null, 'zero allowance has no computable utilization');
  State.hiddenQuotas.add('weekly');
  State.chart={data:{datasets:[]}, options:{scales:{x:{},y:{}}}, getDatasetMeta:()=>({}), update:()=>{}};
  fetch=async()=>({ok:true,status:200,json:async()=>history});
  await fetchHistory('6h');
  checkHistory(State.chart.data.datasets);
  assert.equal(State.chart.data.datasets[1].hidden, true, 'hidden quota stays hidden after refresh');
  assert.equal(State.chart.renderKey.provider, 'ollama', 'history render completed');
})().catch(err=>{console.error(err);process.exitCode=1});
`
	runNodeScript(t, script)
}
