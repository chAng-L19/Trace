import {boundedCache,bindMCPToggleTargets} from './static/interactions.js';
const createContext=values=>vm.createContext(Object.assign(values,{boundedCache,bindMCPToggleTargets,delivery:values.delivery||{close(){}},scopedNotice(){return (...args)=>values.notice?.(...args)}}));
import assert from 'node:assert/strict';
import fs from 'node:fs';
import vm from 'node:vm';
import {catalogVisible,evidenceKey,evidenceManager,catalogDetail,runDeleteForm,evidenceDeleteForm} from './static/evidence-manager.js';
import {evidenceReading,evidenceCard,evidenceDetail} from './static/evidence.js';
import {renderPage} from './static/views.js';

const entry=(run,deleted=false)=>({run_id:run,run_goal:'Goal '+run,run_deleted:deleted,created_at:'2026-10-16T00:00:00Z',evidence:{id:'same-evidence',type:'tool_execution',call_id:'call',request_id:'request',verification:deleted?'invalid':'verified',content:'{"stdout":"observed output","exit_code":0}'},report_links:[{kind:'answer',id:'answer:1',title:'响应内容核验',summary:'报告引用本次响应结果',status:'unverified'}],action:{name:'opaque-id',local_name:'Readable Analyzer',remote_name:'remote.inspect',call_id:'call',request_id:'request',arguments:'{"path":"/source"}',result:{stdout:'observed output'}}});
const a=entry('run-a'),b=entry('run-b',true),base={catalogMode:'records',catalog:[a,b],catalogSelected:[evidenceKey(a),evidenceKey(b)]};
assert.notEqual(evidenceKey(a),evidenceKey(b));
const unlinked={...entry('run-c'),report_links:[]};
assert.deepEqual(catalogVisible({catalog:[a,unlinked]}),[a]);
assert.deepEqual(catalogVisible({catalog:[a,unlinked],catalogRelation:'unlinked'}),[unlinked]);
assert.equal(catalogVisible({catalog:[a,unlinked],catalogRelation:'all'}).length,2);
assert.match(evidenceManager(base),/响应内容核验/);
assert.match(evidenceManager(base),/报告引用本次响应结果/);
assert.equal(catalogVisible({...base,catalogQuery:' readable analyzer '}).length,2);
assert.equal(catalogVisible({...base,catalogQuery:'remote.inspect'}).length,2);
assert.deepEqual(catalogVisible({...base,catalogRun:'run-a',catalogStatus:'verified'}),[a]);
assert.deepEqual(catalogVisible({...base,catalogSource:'retained'}),[b]);
const filtered=evidenceManager({...base,catalogRun:'run-a'});
assert.match(filtered,/其中 1 条不在当前筛选中/);
assert.match(filtered,/匹配 1 \/ 2 条/);
assert.match(filtered,/id="catalog-all"[^>]*checked/);
assert.match(evidenceManager({...base,catalogQuery:'no-match'}),/id="catalog-all"[^>]*disabled/);
assert.match(evidenceManager({catalogMode:'records',catalog:[]}),/data-action="catalog-delete-selected"[^>]*disabled/);
assert.match(evidenceDeleteForm([]),/type="submit"[^>]*disabled/);
assert.match(runDeleteForm({id:'run-a',goal:'<script>bad()</script>'},2),/option value="permanent"/);
assert.doesNotMatch(runDeleteForm({id:'run-a',goal:'<script>bad()</script>'}),/<script>/);
const deleteForm=runDeleteForm({id:'a',goal:'test'});
assert.match(deleteForm,/删除独占工作目录（含任务专用临时目录）/);
assert.match(deleteForm,/包括 Worker；仅永久删除时生效/);
assert.match(deleteForm,/默认保留独占工作目录/);
assert.match(deleteForm,/目录外文件（含系统 \/tmp 中的文件）均不在自动删除范围/);
assert.doesNotMatch(deleteForm,/清除该任务生成的文件|清除全部生成文件/);
const fileOption=deleteForm.match(/<input id="run-delete-files"[^>]+>/)?.[0];
assert.match(fileOption,/type="checkbox"/);
assert.doesNotMatch(fileOption,/checked/);
assert.match(catalogDetail(a),/data-action="catalog-action"[^>]*data-run="run-a"/);
assert.match(catalogDetail(a),/data-action="dialog-cancel"/);
assert.doesNotMatch(catalogDetail(b),/data-action="catalog-open-run"/);
assert.match(renderPage({page:'evidence',selected:'',snap:null,...base}),/原始操作记录/);

// The global route must not replace the existing in-task evidence/artifact tabs.
const run={id:'run-a',goal:'Existing task',status:'created',usage:{}},snap={run,messages:[],actions:[a.action],evidence:[a.evidence],result:{evidence_ids:[a.evidence.id]},plan:{},events:[]};
const task={catalogMode:'records',page:'history',selected:run.id,runs:[run],snap,historyDetail:true,historyFilter:'',historyStatus:'',evidenceQuery:'',evidenceStatus:'',tools:[]};
assert.match(renderPage({...task,taskTab:'evidence'}),/阅读完整证据/);
assert.match(renderPage({...task,taskTab:'artifacts'}),/id="artifact-records"/);

// Reusing a projection within a render must not retain stale report links or
// source identities on the next render, even when the record IDs are unchanged.
{
  const record=entry('run-a'),catalog={catalogMode:'records',catalog:[record],catalogSelected:[evidenceKey(record)]};
  assert.match(evidenceManager(catalog),/报告引用本次响应结果/);
  record.report_links=[];
  assert.deepEqual(catalogVisible(catalog),[]);
  assert.doesNotMatch(evidenceManager(catalog),/class="catalog-row"/);
  assert.deepEqual(catalog.catalogSelected,[evidenceKey(record)],'filter changes preserve selected identities');
  record.report_links=[{kind:'answer',id:'answer:1',title:'更新的报告标题',summary:'更新的报告摘要',status:'unverified'}];
  catalog.catalogQuery='更新的报告摘要';
  assert.deepEqual(catalogVisible(catalog),[record]);
  assert.match(evidenceManager(catalog),/更新的报告标题/);
  catalog.catalogQuery='报告引用本次响应结果';
  assert.deepEqual(catalogVisible(catalog),[],'search uses only the current projection');
}
{
  const current=structuredClone(task);
  current.taskTab='evidence';current.evidenceQuery='研究结论';
  assert.match(renderPage(current),/阅读完整证据/,'search includes current report presentation');
  current.snap.result={};
  assert.doesNotMatch(renderPage(current),/阅读完整证据/,'removed citations disappear on the next render');
  current.evidenceRelation='all';current.evidenceQuery='';
  const record=current.snap.evidence[0];
  for(const renderer of [evidenceCard,evidenceDetail])assert.match(renderer(record,current.snap),/data-action="action-detail"[^>]*data-request="request"/);
  current.snap.actions.push({...current.snap.actions[0]});
  assert.doesNotMatch(renderPage(current),/data-action="action-detail"/,'duplicate request/call identities never gain a source link');
  for(const renderer of [evidenceCard,evidenceDetail])assert.doesNotMatch(renderer(record,current.snap),/data-action="action-detail"/);
  current.snap.actions.pop();record.run_id='other-run';
  for(const renderer of [evidenceCard,evidenceDetail])assert.doesNotMatch(renderer(record,current.snap),/data-action="action-detail"/,'matching request/call IDs cannot cross runs');
  assert.doesNotMatch(renderPage(current),/data-action="action-detail"/);
}

// A visible report status and a source check may disagree. Neither is a
// substitute for the other; the exact source event carries its own run ID.
{
  const live=entry('live task'),retained=entry('hidden task',true);
  Object.assign(live.evidence,{source_event_sequence:81,request_id:'req-needle',content_hash:'digest-needle'});
  live.action.request_id='req-needle';
  retained.evidence.source_event_sequence=81;
  live.report_links.push({kind:'check',id:'check-42',title:'补充核对',summary:'不同判断',status:'conflict'});
  const catalog={catalogMode:'records',catalog:[live,retained],selected:'unrelated'};
  for(const query of ['#81','req-needle','digest-needle','check-42','补充核对']){
    const rows=catalogVisible({...catalog,catalogQuery:query});
    assert.deepEqual(rows,query==='#81'?[live,retained]:[live],query);
  }
  const html=evidenceManager(catalog);
  assert.match(html,/href="#history\/live%20task\?tab=events&amp;event=81"/);
  assert.doesNotMatch(html,/href="#history\/(?:hidden%20task|unrelated)/);
  assert.match(html,/来源完整[\s\S]*结论条目 · 未验证[\s\S]*验收 · 冲突/);
  assert.match(html,/报告明确引用 · 2 处/);
  assert.match(html,/data-action="catalog-action" data-run="live task" data-id="same-evidence"/);
  assert.match(catalogDetail(live),/来源事件<\/dt><dd>#81<\/dd>/);
  assert.ok(catalogDetail(live).indexOf('req-needle')<catalogDetail(live).indexOf('报告中的引用用途'));
  assert.match(evidenceManager({...catalog,catalogError:'<read failed>'}),/role="alert">&lt;read failed&gt; · 下方为上次读取的记录/);
  assert.doesNotMatch(evidenceManager({catalogMode:'records',catalogError:'error'}),/尚无证据|正在读取原始操作记录/);
}
{
  const catalog=[entry('verified'),entry('unknown'),entry('conflict'),entry('absent'),entry('missing')];
  for(const record of catalog)record.evidence.verification=record.run_id==='absent'?'':record.run_id;
  const records={catalogMode:'records',catalog};
  for(const [filter,text,expected] of [['unknown','来源未知',1],['conflict','来源冲突',2],['__unset__','来源状态未记录',3],['missing','来源缺失',4]]){
    const state={...records,catalogStatus:filter};
    assert.deepEqual(catalogVisible(state),[catalog[expected]]);
    const html=evidenceManager(state);
    assert.ok(html.includes(`value="${filter}" selected>${text}</option>`));
    assert.ok(html.slice(html.indexOf('class="catalog-audit"')).includes(text));
    assert.doesNotMatch(html,/class="status verified"/);
  }
  const emptyFilter=evidenceManager({...records,catalog:[catalog[0]],catalogStatus:'__unset__'});
  assert.match(emptyFilter,/value="__unset__" selected>来源状态未记录/);
  assert.match(emptyFilter,/没有匹配证据/);
  catalog[0].report_links[0].status='unknown';
  assert.match(evidenceManager(records),/结论条目 · 未知 · 待核对/);
}
{
  const scoped=structuredClone(task);
  scoped.taskTab='evidence';scoped.catalog=[b];scoped.catalogQuery='ignored global filter';
  const evidence=scoped.snap.evidence[0];evidence.source_event_sequence=42;
  scoped.evidenceQuery='#42';
  const html=renderPage(scoped);
  assert.match(html,/data-mode="chains" aria-pressed="false"/);
  assert.match(html,/data-mode="records" aria-pressed="true"/);
  assert.match(html,/href="#history\/run-a\?tab=events&amp;event=42"/);
  assert.doesNotMatch(html,/catalog-delete|catalog-run|catalog-all|Goal run-b|ignored global filter/);
  assert.match(html,/href="#evidence\/records"/);
  scoped.snap.result={};
  assert.match(renderPage(scoped),/另有 1 条未被报告引用/);
  assert.match(renderPage({...scoped,evidenceRelation:'all'}),/阅读完整证据/);
  evidence.run_id='other';
  assert.doesNotMatch(renderPage({...scoped,evidenceRelation:'all'}),/tab=events&amp;event=42/);
  scoped.snap.projection='activity';
  assert.doesNotMatch(renderPage(scoped),/尚无证据|没有匹配证据|阅读完整证据/);
}

const source=fs.readFileSync(new URL('./static/app.js',import.meta.url),'utf8');
const section=(start,end)=>source.slice(source.indexOf(start),source.indexOf(end,source.indexOf(start)));
const deferred=()=>{let resolve,reject;const promise=new Promise((yes,no)=>{resolve=yes;reject=no});return {promise,resolve,reject}};
function harness(){
  const dialog={open:true,showModal(){this.open=true},close(){this.open=false;context.detailRevision++}},title={textContent:'old'},content={innerHTML:'old'};
  const elements={'#detail-dialog':dialog,'#dialog-title':title,'#dialog-content':content};
  const context={state:{page:'evidence',selected:'unrelated',...structuredClone(base)},navigation:0,detailRevision:0,$:selector=>elements[selector],api:async()=>a,
    chainEvents:{action:async()=>false,submit:async()=>false},mcpStatus:{close(){},open(){}},applyPending(){},render(){},catalogVisible,evidenceKey,catalogDetail,runDeleteForm,evidenceDeleteForm,esc:String,
    notice(){},readable:()=>'<arguments/>',toolOutput:()=>'<result/>',rawDetails:()=>'<raw/>',btnCatalogBack:()=>'<back/>'};
  createContext(context);
  vm.runInContext(section('function showDetail(','async function copyPath'),context);
  vm.runInContext(section('async function dispatch(','async function submit'),context);
  vm.runInContext(section('async function submit(','async function runIntegration'),context);
  return {context,dialog,title,content,run:code=>vm.runInContext(code,context)};
}

// Out-of-order fetches must follow the latest click, even if the older fetch
// returns first. Run identity must come from the card, never state.selected.
{
  const h=harness(),first=deferred(),second=deferred(),paths=[];
  h.context.api=path=>{paths.push(path);return paths.length===1?first.promise:second.promise};
  const p1=h.run("dispatch('catalog-detail',{dataset:{run:'run-a',id:'same-evidence'}})");
  const p2=h.run("dispatch('catalog-detail',{dataset:{run:'run-b',id:'same-evidence'}})");
  first.resolve(a);await p1;second.resolve(b);await p2;
  assert.deepEqual(paths,['/evidence/run-a/same-evidence','/evidence/run-b/same-evidence']);
  assert.match(h.content.innerHTML,/Goal run-b/);
  assert.doesNotMatch(h.content.innerHTML,/Goal run-a/);
}
for(const change of ['close','navigation','another-detail']){
  const h=harness(),reply=deferred();h.context.api=()=>reply.promise;
  const pending=h.run("dispatch('catalog-action',{dataset:{run:'run-a',id:'same-evidence'}})");
  if(change==='close')h.dialog.close();
  if(change==='navigation')h.context.navigation++;
  if(change==='another-detail')h.run("showDetail('new','new detail')");
  const original=h.content.innerHTML;
  reply.resolve(a);await pending;
  assert.equal(h.content.innerHTML,original,change+' must invalidate pending catalog detail');
}
for(const formID of ['run-delete-form','catalog-delete-form']){
  for(const change of ['close','navigation','another-detail']){
    const h=harness(),reply=deferred();
    h.context.api=()=>reply.promise;
    h.context.loadCatalog=async()=>{};h.context.refresh=async()=>{};h.context.forgetDeletedRun=()=>{};
    const previousSelector=h.context.$;
    h.context.$=selector=>selector==='#retain-run-evidence'?{checked:true}:previousSelector(selector);
    h.context.form={id:formID,dataset:{run:'run-a',keys:JSON.stringify([evidenceKey(a)])},isConnected:true,querySelector:()=>({value:'hide',checked:true})};
    const pending=h.run('submit(form)');
    if(change==='close')h.dialog.close();
    if(change==='navigation')h.context.navigation++;
    if(change==='another-detail')h.run("showDetail('new','new detail')");
    const original=h.content.innerHTML,open=h.dialog.open;
    reply.resolve({deleted:true});await pending;
    assert.equal(h.content.innerHTML,original,formID+' completion replaced '+change+' detail');
    assert.equal(h.dialog.open,open,formID+' completion closed '+change+' detail');
  }
}
for(const [mode,checked,workdirsDeleted,cleanupWarning] of [
  ['permanent',false,0,''],['permanent',true,2,''],['permanent',true,0,''],['permanent',true,1,''],
  ['permanent',true,1,'记录已移除，暂存文件清理未完成'],['permanent',false,0,'记录已移除，暂存文件清理未完成'],['hide',true,0,'']
]){
  const h=harness(),calls=[],notices=[];
  h.context.api=async(...args)=>{calls.push(args);return {permanent:mode==='permanent',run_ids:['run-a','child-a'],workdirs_deleted:workdirsDeleted,cleanup_warning:cleanupWarning}};
  h.context.notice=(...args)=>notices.push(args);
  h.context.refresh=async()=>{};h.context.forgotten=[];h.context.forgetDeletedRun=id=>h.context.forgotten.push(id);
  h.context.form={id:'run-delete-form',dataset:{run:'run-a'},querySelector:selector=>selector==='#run-delete-mode'?{value:mode}:{checked}};
  await h.run('submit(form)');
  assert.equal(calls.length,1,'deletion must not add a request or confirmation step');
  assert.equal(calls[0][0],'/runs/run-a');assert.equal(calls[0][1],'DELETE');assert.equal(calls[0][2].mode,mode);
  assert.equal(calls[0][2].delete_files,mode==='permanent'&&checked?true:undefined);
  assert.deepEqual(Array.from(h.context.forgotten),['run-a','child-a']);
  assert.equal(notices.length,1);
  const [message,isError]=notices[0];
  assert.equal(isError,!!cleanupWarning);
  if(cleanupWarning){assert.equal(message,cleanupWarning);continue}
  if(mode==='hide'){
    assert.match(message,/会话已隐藏，历史和证据保留/);
    assert.doesNotMatch(message,/已永久删除|已清理/);
    continue;
  }
  assert.match(message,/会话及 1 个 Worker 子运行已永久删除/);
  assert.match(message,/目录外文件及系统 \/tmp 不在自动删除范围/);
  if(checked){
    assert.ok(message.includes(`已清理 ${workdirsDeleted} 个独占工作目录（含任务专用临时目录）`));
    assert.doesNotMatch(message,/已保留/);
  }else{
    assert.match(message,/未勾选删除文件，独占工作目录（含任务专用临时目录）已保留/);
    assert.doesNotMatch(message,/已清理/);
  }
}
{
  const h=harness();h.context.api=async()=>{throw new Error('source not available')};
  await assert.rejects(h.run("dispatch('catalog-detail',{dataset:{run:'run-a',id:'same-evidence'}})"),/source not available/);
  assert.deepEqual(Array.from(h.context.state.catalogSelected),base.catalogSelected);
  h.run("dispatch('dialog-cancel',{dataset:{}})");
  assert.deepEqual(Array.from(h.context.state.catalogSelected),base.catalogSelected);
}

// Execute the real checkbox handler: select-all only changes visible keys,
// leaving selections from another filter intact.
{
  let change;
  const state={...structuredClone(base),catalogRun:'run-a',catalogSelected:[evidenceKey(b)]};
  const context={state,Set,catalogVisible,evidenceKey,render(){},document:{addEventListener:(type,fn)=>{change=fn}}};
  createContext(context);
  vm.runInContext(section("document.addEventListener('change'","document.addEventListener('input'"),context);
  change({target:{id:'catalog-all',checked:true,dataset:{},closest:()=>null,matches:()=>false}});
  assert.deepEqual(new Set(state.catalogSelected),new Set([evidenceKey(a),evidenceKey(b)]));
  change({target:{id:'catalog-all',checked:false,dataset:{},closest:()=>null,matches:()=>false}});
  assert.deepEqual(Array.from(state.catalogSelected),[evidenceKey(b)]);
}

// A reopened confirmation is a new DOM form. Completion must release its
// pending controls too, not only the original (now detached) submitted form.
{
  const controls=[{tagName:'INPUT',type:'checkbox',disabled:false,checked:false,dataset:{},closest:()=>null},{tagName:'BUTTON',type:'submit',disabled:false,textContent:'确认删除',dataset:{},closest:()=>null},{tagName:'INPUT',disabled:true,dataset:{},closest:()=>null}];
  const form={id:'run-delete-form',tagName:'FORM',dataset:{run:'run-a'},attrs:{},setAttribute(k,v){this.attrs[k]=v},removeAttribute(k){delete this.attrs[k]},querySelectorAll(selector){return selector.includes('data-pending-disabled')?controls.filter(control=>control.dataset.pendingDisabled!==undefined):controls}};
  const pending=new Set(),context={pending,state:{selected:''},viewScope:()=> 'evidence',document:{querySelectorAll:selector=>selector.includes('form')?[form]:selector.includes('data-pending-disabled')?controls.filter(control=>control.dataset.pendingDisabled!==undefined):[]}};
  createContext(context);
  vm.runInContext(section('function operationKey(','async function saveConfig'),context);
  context.form=form;
  const key=vm.runInContext('operationKey(form)',context);pending.add(key);
  vm.runInContext('applyPending()',context);
  assert.ok(controls.every(control=>control.disabled));
  assert.equal(controls[1].textContent,'确认删除','pending must not replace button text or nested DOM');
  pending.delete(key);
  vm.runInContext('applyPending()',context);
  assert.equal(controls[0].disabled,false,'reopened failed confirmation must be retryable');
  assert.equal(controls[0].checked,false,'pending recovery must preserve retention choice');
  assert.equal(controls[1].textContent,'确认删除');
  assert.equal(controls[2].disabled,true,'pending recovery must preserve originally disabled fields');
  assert.equal(form.attrs['aria-busy'],undefined);
}
console.log('Evidence manager checks passed: global routing, task tabs, filtered selection, cross-run identity, asynchronous detail isolation, and retryable pending forms.');

assert.match(evidenceManager(base),/id="catalog-all" data-ephemeral="true"/);
assert.match(evidenceReading({type:'tool_execution',content:JSON.stringify({exit_code:0,artifacts:[{kind:'stdout',bytes:24001}]})}).summary,/输出已归档/);
