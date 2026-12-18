import {boundedCache} from './static/interactions.js';
const createContext=values=>vm.createContext(Object.assign(values,{boundedCache,scopedNotice(){return (...args)=>values.notice?.(...args)}}));
import assert from 'node:assert/strict';
import fs from 'node:fs';
import vm from 'node:vm';
import {chainPanel,chainDetail,chainVisible,chainComposeForm} from './static/evidence-chains.js';
import {evidenceManager,evidenceKey} from './static/evidence-manager.js';
import {createChainEvents} from './static/evidence-chain-events.js';
const chain={id:'chain-one',name:'入口→响应核对',summary:'保留两步可复用路径',content_hash:'hash',steps:[{run_id:'one',evidence_id:'same',content_hash:'a'},{run_id:'two',evidence_id:'same',content_hash:'b'}]};
const entry={run_id:'one',run_goal:'source',verification:'unverified',chain,operations:chain.steps.map((step,i)=>({...step,verification:i?'unverified':'verified',action:{name:'exec',arguments:JSON.stringify({command:'step-'+i})},evidence:{id:'same',type:'tool_execution',verification:i?'unverified':'verified',content:JSON.stringify({stdout:'output-'+i,stderr:'',exit_code:i}),content_hash:step.content_hash}}))};
const state={chains:[entry],runs:[],snap:{run:{id:'target'},evidence_chain_refs:[{source_run_id:'one',chain_id:'chain-one',chain_hash:'hash',purpose:'支撑目标结论'}]}};
assert.equal(chainVisible(state,'target').length,1);
assert.equal(chainVisible(state,'target')[0].verification,'unverified');
assert.match(chainPanel(state,'target'),/支撑目标结论/);
assert.equal(chainVisible(state,'one').length,1,'own chain and matching citation share a row');
assert.equal(chainVisible({...state,snap:{run:{id:'target'}}},'target').length,0);
assert.equal(chainVisible({...state,chainQuery:'响应'}).length,1);
const purposePage={...state,chains:[{...entry,purpose:'purpose-only-hit',reference:true}],chainsPage:{total:1},chainsScope:'target',chainQuery:'purpose-only-hit'};
assert.equal(chainVisible(purposePage,'target').length,1,'server query matching reference purpose survives page rendering');
assert.match(chainPanel(purposePage,'target'),/purpose-only-hit/);
const list=evidenceManager(state);assert.match(list,/操作证据链/);assert.match(list,/2 个操作/);assert.doesNotMatch(list,/output-0/);
const detail=chainDetail(entry);assert.match(detail,/id="chain-step-0"/);assert.match(detail,/id="chain-step-1"/);assert.doesNotMatch(detail,/id="chain-step-[01]"[^>]*open/);assert.match(detail,/step-0/);assert.match(detail,/output-1/);
assert.match(chainPanel({chains:[]}),/暂无操作证据链/);
assert.doesNotMatch(chainDetail({...entry,chain:{...chain,name:'<script>bad</script>'}}),/<script>/);
const rows=chain.steps.map((step,i)=>({run_id:step.run_id,run_goal:'source',evidence:{id:step.evidence_id,content_hash:step.content_hash,source_event_sequence:i},action:{name:'exec'}}));
assert.match(chainComposeForm(rows,[{id:'one',goal:'source'}],['two/same']),/value="two\/same"[^>]*checked/);
const evolved=chainComposeForm(rows,[{id:'one',goal:'source'}],['two/same','one/same'],[{...chain.steps[1],label:'先检查响应'},{...chain.steps[0],label:'再核对入口'}]);
assert.ok(evolved.indexOf('value="two/same"')<evolved.indexOf('value="one/same"'));
assert.match(evolved,/name="chain-label" value="先检查响应"/);
assert.match(chainPanel({...state,chains:[{...entry,chain:{...chain,variant:'浏览器方法',applicability:'命令行受限'}}]}),/浏览器方法.*命令行受限/);
console.log('Operation evidence chains: one row per path, independent steps, run-qualified reuse, escaped summaries and raw-record separation passed.');
assert.equal(chainVisible({...state,chains:[]},'target')[0].verification,'invalid');
assert.equal(chainVisible({...state,snap:{...state.snap,evidence_chain_refs:[{source_run_id:'one',chain_id:'chain-one',chain_hash:'changed'}]}},'target')[0].verification,'invalid');

// Page metadata describes current content, while actions must retain the
// referenced hash. A verified current row cannot overwrite the conflict.
{
  const changed={...entry,reference:true,expected_hash:'fixed-v1',source_status:'changed',source_reason:'<content changed>',verification:'verified',history_readable:false};
  const page={chainsScope:'target',chains:[changed],chainsPage:{total:73,next_before:'opaque-cursor'}};
  const html=chainPanel(page,'target');
  assert.match(html,/固定引用与当前版本不一致/);
  assert.match(html,/固定 SHA256 <code>fixed-v1<\/code>/);
  assert.match(html,/当前 SHA256 <code>hash<\/code>/);
  assert.match(html,/当前内容 · 来源完整/);
  assert.match(html,/历史内容不可读取/);
  assert.match(html,/&lt;content changed&gt;/);
  assert.match(html,/data-action="chain-unreference"[^>]*data-hash="fixed-v1" data-target="target"/);
  assert.doesNotMatch(html,/data-hash="hash"/);
  assert.match(html,/本页 1 \/ 73 条链路/);
  assert.match(html,/data-before="opaque-cursor"/);
  assert.doesNotMatch(chainPanel({...page,chainsError:'target error'},'another'),/target error|73 条链路|opaque-cursor|fixed-v1|入口→响应核对/);
  assert.match(chainPanel({chains:[],chainQuery:'absent'}),/没有匹配的证据链/);
  assert.doesNotMatch(chainDetail(entry),/历史内容可读取/,'missing metadata cannot assert readable history');
}
{
  const current={page:'history',selected:'second',chainsScope:'first',chains:[entry],chainsPage:{total:73}};
  const controller=createChainEvents({state:current,api:async()=>{throw new Error('second failed')},render(){}});
  await controller.load();
  const html=chainPanel(current,'second');
  assert.match(html,/role="alert"[^>]*>second failed/);
  assert.doesNotMatch(html,/暂无操作证据链|正在读取操作证据链|73 条链路|入口→响应核对/);
}

// Exercise actual asynchronous detail controller: latest click/close wins.
for(const mode of ['second','close','navigation']){
  let revision=0,shown='',resolveA;
  const pendingA=new Promise(resolve=>resolveA=resolve);
  const controller=createChainEvents({state:{chains:[],selected:'target'},api:path=>path.endsWith('/first')?pendingA:Promise.resolve({...entry,chain:{...chain,name:'latest'}}),showDetail:(_,html)=>{shown=html;revision++},render(){},refresh:async()=>{},notice(){},beginDetail:()=>++revision,isCurrent:token=>token===revision});
  const first=controller.action({dataset:{action:'chain-detail',run:'one',id:'first'}});
  if(mode==='second')await controller.action({dataset:{action:'chain-detail',run:'one',id:'second'}});else revision++;
  const before=shown;resolveA(entry);await first;assert.equal(shown,before,mode+' invalidates old response');
}
// Exercise production mutation -> refresh -> scoped/mode-specific load.
const app=fs.readFileSync(new URL('./static/app.js',import.meta.url),'utf8');
for(const page of ['evidence','history'])for(const mode of ['chains','records'])for(const mutation of ['unreference','chain-delete','catalog-delete']){
  const calls=[],s={page,selected:'target',historyDetail:page==='history',taskTab:'evidence',catalogMode:mode,runs:[],catalogSelected:[]};
  const api=async(path,method='GET')=>{calls.push({path,method});if(method!=='GET')return {};if(path.startsWith('/evidence-chains'))return [entry];if(path==='/evidence')return rows;return {run:{id:'target'}}};
  const ctx=createContext({state:s,api,catalogRevision:0,navigation:0,detailRevision:0,evidenceKey,render(){},notice(){},connection(){},refreshList:async()=>{},refreshRun:()=>api('/runs/target?view=workspace'),$:()=>({close(){}})});
  vm.runInContext(app.slice(app.indexOf('async function refresh(){'),app.indexOf('function forgetDeletedRun(')),ctx);
  const controller=createChainEvents({state:s,api,showDetail(){},render(){},refresh:()=>vm.runInContext('refresh()',ctx),notice(){},beginDetail:()=>0,isCurrent:()=>true});ctx.chainEvents=controller;
  if(mutation==='unreference')await controller.action({dataset:{action:'chain-unreference',target:'target',run:'one',id:'chain-one',hash:'hash'}});
  else if(mutation==='chain-delete')await controller.submit({id:'chain-delete-form',dataset:{run:'one',chain:'chain-one'}});
  else{vm.runInContext(app.slice(app.indexOf('async function submit('),app.indexOf('async function runIntegration(')),ctx);ctx.form={id:'catalog-delete-form',dataset:{keys:JSON.stringify(['one/same'])}};await vm.runInContext('submit(form)',ctx)}
  const gets=calls.filter(c=>c.method==='GET').map(c=>c.path);
  assert.equal(gets.filter(p=>p.startsWith('/evidence-chains')).length,mode==='chains'?1:0);
  if(mode==='chains')assert.ok(gets.includes('/evidence-chains?limit=40'+(page==='history'?'&run=target':'')));
  assert.equal(gets.filter(p=>p==='/evidence').length,mode==='records'&&page==='evidence'?1:0);
  assert.equal(calls.filter(c=>c.method==='DELETE').length,1);
}
// Use the application's real token callbacks and task-tab dispatcher, not a
// second implementation of dialog ownership in the test.
function detailHarness(api,{open=false,refresh=async()=>{}}={}){
  const dialog={open},shown=[],messages=[];
  const state={page:'history',historyDetail:true,selected:'target',taskTab:'evidence',catalogMode:'chains',runs:[],catalogSelected:[]};
  const ctx=createContext({state,api,createChainEvents,navigation:0,detailRevision:0,runControllers:new Map(),
    conversationHistory:{cancel(){}},history:{replaceState(){}},runLink:()=>'',loadCatalog:async()=>{},loadEventHistory:async()=>{},
    refresh,refreshRun:async()=>{},render(){},notice:message=>messages.push(message),$:()=>dialog,
    showDetail(title,html){dialog.open=true;ctx.detailRevision++;shown.push({title,html})}});
  const start=app.indexOf('const chainEvents=createChainEvents('),end=app.indexOf('const runManagement=',start);
  assert.ok(start>=0&&end>start,'production chain event wiring must remain discoverable');
  vm.runInContext(app.slice(start,end),ctx);
  vm.runInContext(app.slice(app.indexOf('async function dispatch('),app.indexOf('async function submit(')),ctx);
  return {state,dialog,shown,messages,ctx,controller:vm.runInContext('chainEvents',ctx)};
}
const deferredDetail=()=>{let resolve;const promise=new Promise(done=>resolve=done);return {promise,resolve}};
const chainAction=(action,dialog)=>({dataset:{action,run:'one',id:'first',hash:'hash'},closest:()=>dialog||null});
for(const action of ['chain-detail','chain-compose'])for(const switchTo of ['records','records-roundtrip','task-tab','task-roundtrip']){
  const pending=deferredDetail();
  const h=detailHarness(path=>path==='/evidence?run=target'||path==='/evidence-chains/one/first?hash=hash'?pending.promise:Promise.resolve([]));
  const request=h.controller.action(chainAction(action));
  if(switchTo.startsWith('records')){
    await h.controller.action({dataset:{action:'catalog-mode',mode:'records'}});
    if(switchTo==='records-roundtrip')await h.controller.action({dataset:{action:'catalog-mode',mode:'chains'}});
  }else{
    await vm.runInContext("dispatch('task-tab',{dataset:{tab:'assets'}})",h.ctx);
    if(switchTo==='task-roundtrip')await vm.runInContext("dispatch('task-tab',{dataset:{tab:'evidence'}})",h.ctx);
  }
  pending.resolve(action==='chain-compose'?rows:entry);await request;
  assert.equal(h.shown.length,0,action+' '+switchTo+' invalidates an old view even after A -> B -> A');
  assert.equal(h.dialog.open,false);
}
{
  const pending=deferredDetail(),h=detailHarness(path=>path.startsWith('/evidence-chains/one/')?pending.promise:Promise.resolve([]));
  const request=h.controller.action(chainAction('chain-detail'));
  await h.controller.action({dataset:{action:'catalog-mode',mode:'chains'}});
  pending.resolve(entry);await request;
  assert.equal(h.shown.length,1,'clicking the current mode does not cancel an owned detail');
}
for(const action of ['chain-detail','chain-reference','chain-evolve','chain-delete','chain-compose']){
  const pending=deferredDetail(),h=detailHarness(()=>pending.promise,{open:true});
  const request=h.controller.action(chainAction(action,h.dialog)),revision=h.ctx.detailRevision;
  h.dialog.open=false; // Native close is synchronous; its close event is queued.
  pending.resolve(action==='chain-compose'?rows:entry);await request;
  assert.equal(h.ctx.detailRevision,revision,'no delayed close event has run');
  assert.equal(h.shown.length,0,action+' must retain its original open dialog owner');
  assert.equal(h.dialog.open,false);
}
// Evolving a chain has a second read phase after its original detail.
for(const dismissal of ['native-close','view-roundtrip']){
  const pending=deferredDetail(),reading=deferredDetail();
  const h=detailHarness(path=>{
    if(path==='/evidence'){reading.resolve();return pending.promise}
    return Promise.resolve(path.startsWith('/evidence-chains/one/')?entry:[]);
  },{open:true});
  const request=h.controller.action(chainAction('chain-evolve',h.dialog));
  await reading.promise;
  if(dismissal==='native-close')h.dialog.open=false;
  else{
    await h.controller.action({dataset:{action:'catalog-mode',mode:'records'}});
    await h.controller.action({dataset:{action:'catalog-mode',mode:'chains'}});
  }
  pending.resolve(rows);await request;
  assert.equal(h.shown.length,0,'second-phase evolve read must respect '+dismissal);
}
function chainForm(id,dialog){
  const values={'#chain-target':'target','#chain-owner':'target','#chain-parents':'[]','#chain-name':'owned chain','#chain-summary':'source',
    '#chain-method':'','#chain-variant':'','#chain-applicability':'','#chain-lesson':'','#chain-purpose':'source'};
  return {id,dataset:{run:'one',chain:'chain-one',hash:'hash'},closest:()=>dialog,
    querySelector:selector=>({value:values[selector]}),
    querySelectorAll:selector=>selector==='input[name="chain-step"]:checked'?[{value:'one/same',dataset:{hash:'a'},
      closest:()=>({querySelector:selector=>({value:selector==='[name="chain-order"]'?'1':'source'})})}]:[]};
}
for(const formID of ['chain-delete-form','chain-compose-form','chain-reference-form'])for(const dismissed of [false,true]){
  const pending=deferredDetail(),calls=[];let refreshes=0;
  const h=detailHarness((path,method='GET')=>{calls.push({path,method});return method==='GET'?Promise.resolve(entry):pending.promise},
    {open:true,refresh:async()=>{refreshes++}});
  h.state.catalogMode='records';
  const request=h.controller.submit(chainForm(formID,h.dialog)),revision=h.ctx.detailRevision;
  if(dismissed)h.dialog.open=false;
  pending.resolve(entry);await request;
  assert.equal(calls.filter(call=>call.method!=='GET').length,1,'accepted mutations are not retried or gated');
  assert.equal(refreshes,1,'refresh actual current data even if the originating dialog closed');
  assert.equal(h.shown.length,dismissed?0:1,formID+' uses dialog.open before the close event');
  assert.equal(h.dialog.open,!dismissed);
  if(dismissed){
    assert.equal(h.ctx.detailRevision,revision);
    assert.equal(h.state.catalogMode,'records','dismissed saves cannot change the current view');
    assert.equal(h.messages.length,0);
    assert.equal(calls.filter(call=>call.method==='GET').length,0,'no stale detail follow-up read');
  }
}
{
  const pending=deferredDetail(),h=detailHarness((path,method='GET')=>method==='GET'?pending.promise:Promise.resolve({}),{open:true});
  const request=h.controller.submit(chainForm('chain-reference-form',h.dialog));
  await new Promise(resolve=>setImmediate(resolve));
  h.dialog.open=false;pending.resolve(entry);await request;
  assert.equal(h.shown.length,0,'closing during the post-save detail read cannot reopen the dialog');
}
console.log('Evidence detail ownership: real view switches, A -> B -> A, native close windows and accepted mutations covered.');

// Concurrent reads are coalesced; a late Run A response never replaces Run B.
{
  let resolveA,resolveB;const calls=[],s={page:'history',selected:'A'};
  const pendingA=new Promise(r=>resolveA=r),pendingB=new Promise(r=>resolveB=r);
  const controller=createChainEvents({state:s,api:path=>{calls.push(path);return path.endsWith('A')?pendingA:pendingB},render(){},refresh(){},notice(){}});
  const a=controller.load(),again=controller.load();assert.equal(calls.length,1);
  s.selected='B';const b=controller.load();resolveB([{run_id:'B'}]);await b;resolveA([{run_id:'A'}]);await Promise.all([a,again]);
  assert.equal(s.chainsScope,'B');assert.equal(s.chains[0].run_id,'B');
  await controller.action({dataset:{action:'catalog-mode',mode:'records'}});assert.equal(calls.length,2,'Run records reuse snapshot');
}
console.log('Evidence refresh: scoped mode-specific reads, coalescing and late-navigation protection passed.');

// A mutation invalidates an in-flight scoped list and coalesces one follow-up.
{
  const calls=[],s={page:'history',selected:'A'};
  const controller=createChainEvents({state:s,api:path=>new Promise(resolve=>calls.push({path,resolve})),render(){},refresh(){},notice(){}});
  const first=controller.load(),second=controller.load(true);calls[0].resolve([{run_id:'stale'}]);await new Promise(r=>setImmediate(r));assert.equal(calls.length,2);assert.equal(s.chains,undefined);calls[1].resolve([{run_id:'fresh'}]);await Promise.all([first,second]);assert.equal(s.chains[0].run_id,'fresh');
}
