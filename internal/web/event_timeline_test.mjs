import assert from 'node:assert/strict';
import fs from 'node:fs';
import vm from 'node:vm';
import {timelineSources,readTimeline,timelinePanel,recordedActionDetail,eventActionButton} from './static/event-timeline.js';
import {resultPanel} from './static/workforms.js';
import {renderExplorationDetail,childReportKey} from './static/exploration.js';
import {directRunningWorkers,esc} from './static/ui.js';

const snap={run:{id:'root',status:'completed'},result:{status:'incomplete',cleanup_status:'unknown',answers:[]},workers:[{run_id:'child',task_id:'w2',status:'running'},{run_id:'missing',task_id:'w3',status:'paused'}],plan:{tasks:[]}};
const s={snap,runs:[{id:'child',parent_run_id:'root',parent_task_id:'w2'},{id:'fork',parent_run_id:'root'},{id:'grandchild',parent_run_id:'child',parent_task_id:'g'}]};
const sources=timelineSources(s);assert.deepEqual(sources.map(x=>x.id),['root','child','missing']);
const event=(summary,fraction)=>({sequence:8,created_at:'2026-12-01T00:00:00.'+fraction+'Z',summary,type:'tool_result',data:{call_id:'same',evidence_id:'ev-8'}});
const pages=await readTimeline(sources,async path=>{
  const id=path.split('/')[2];assert.ok(path.includes('view=timeline'));
  if(id==='missing')throw new Error('missing source');
  if(id==='child'){assert.match(path,/parent_run_id=root/);assert.match(path,/parent_task_id=w2/)}
  return {run_id:id,parent_run_id:id==='child'?'root':'',parent_task_id:id==='child'?'w2':'',after:0,through:8,events:[event(id+' entry',id==='child'?'000000001':'000000002')]};
},new AbortController().signal);
const html=timelinePanel({...s,jointHistory:{run:'root',total:3,pages}});
assert.ok(html.indexOf('child entry')<html.indexOf('root entry'));
assert.match(html,/missing source/);assert.match(html,/#history\/child\?tab=events&amp;event=8/);assert.match(html,/data-run="child" data-event="8"/);
assert.equal(eventActionButton('root',{type:'tool_result',data:{call_id:'same'}}),'');
const [wrong]=await readTimeline([sources[1]],async()=>({run_id:'child',parent_run_id:'other',events:[]}),new AbortController().signal);
assert.ok(wrong.error);assert.equal(wrong.page,undefined);
const hash='a'.repeat(64),raw=recordedActionDetail('child',8,{request_id:'r2',call_id:'same',result:{artifacts:[{hash,kind:'stdout'}]}},0);
assert.ok(raw.includes('data-hash="'+hash+'"'));assert.ok(raw.includes('visit 0'));
assert.equal(directRunningWorkers(snap),1);
const result=resultPanel(snap);for(const text of ['记录状态','completed','业务结果','incomplete','清理状态','unknown','登记答案</dt><dd>0','外部接受回执'])assert.ok(result.includes(text),text);
assert.match(resultPanel({...snap,run:{...snap.run,status:'running',execution_active:false}}),/<dt>记录状态<\/dt><dd><span class="status running"/,'the durable state remains explicitly labeled, not rewritten');
const sourceDisclosure=timelinePanel(s);
assert.match(sourceDisclosure,/<details class="timeline-source-details" id="timeline-sources-root">/,'source details have stable identity and start collapsed');
assert.match(sourceDisclosure,/<summary>[\s\S]*?联合来源 3（含当前）[\s\S]*?未核实 2[\s\S]*?<\/summary>/,'unconfirmed source count stays visible');
const receipt={source_status:'available',parent_run_id:'root',task_id:'w2',worker_id:'w',visit:2,source_run_id:'child',source_hash:'pinned',run_status:'completed',result_status:'incomplete',answer_count:0,source_action_count:10,recent_action_refs:[{request_id:'r2',call_id:'same'}]};
const detail=renderExplorationDetail({...snap,child_reports:[receipt]},'child-report:'+childReportKey(receipt,true));
assert.match(detail,/Action 总数：10/);assert.match(detail,/未汇总外部接受数/);assert.match(detail,/data-run="child" data-request="r2" data-call="same"/);assert.match(detail,/回执 visit 2/);

// Same-parent task mismatches and ordinary forks never contribute a body or links.
for(const header of [
  {parent_run_id:'root',parent_task_id:'another-task'},
  {parent_run_id:'root',parent_task_id:''},
  {parent_run_id:'root'}
]){
  const failed=await readTimeline([sources[1]],async()=>({run_id:'child',...header,events:[event('wrong-task secret','000000001')]}),new AbortController().signal);
  assert.ok(failed[0].error);assert.equal(failed[0].page,undefined);
  const html=timelinePanel({...s,jointHistory:{run:'root',total:1,pages:failed}});
  assert.ok(!html.includes('wrong-task secret'));assert.ok(!html.includes('data-run="child"'));assert.ok(!html.includes('#history/child'));
}
assert.ok(!timelinePanel(s).includes('#history/child'),'unconfirmed source must not link to child logs');
for(const hints of [
  {plan:{tasks:[{id:'task-B',child_run_id:'child'}]}},
  {child_reports:[{source_run_id:'child',parent_run_id:'other-parent',task_id:'w2'}]},
  {child_reports:[{source_run_id:'child',task_id:'w2'}]}
]){
  const state={...s,snap:{...snap,...hints}},source=timelineSources(state).find(row=>row.id==='child');
  assert.match(source.error,/冲突/);
  const failed=await readTimeline([source],async()=>{assert.fail('conflicting identity read the source')},new AbortController().signal);
  assert.equal(failed[0].page,undefined);assert.match(failed[0].error,/冲突/);
  const html=timelinePanel({...state,jointHistory:{run:'root',total:1,pages:failed}});
  assert.ok(!html.includes('#history/child'));assert.ok(!html.includes('data-run="child"'));assert.match(html,/task-B|other-parent|父 Run 缺失/);
}
const incomplete=timelineSources({snap:{run:snap.run,workers:[{run_id:'incomplete'}]}})[1];
assert.match(incomplete.error,/缺失/);
await readTimeline([incomplete],async()=>{assert.fail('incomplete identity read the source')},new AbortController().signal);
const controller=new AbortController();controller.abort();
await assert.rejects(()=>readTimeline(sources,async()=>{assert.fail('aborted request was dispatched')},controller.signal),{name:'AbortError'});

// Match the real receipt JSON distinction: new explicit zero versus legacy absence.
const legacyReceipt={...receipt};delete legacyReceipt.source_action_count;
for(const [item,want] of [[{...receipt,source_action_count:0},'0'],[legacyReceipt,'未记录']]){
  const roundtrip=JSON.parse(JSON.stringify(item));
  const html=renderExplorationDetail({...snap,child_reports:[roundtrip]},'child-report:'+childReportKey(roundtrip,true));
  assert.ok(html.includes('Action 总数：'+want));
  if(want==='未记录')assert.ok(!html.includes('Action 总数：0'));
}

// A refresh can reveal contradictory hints after an earlier successful read.
const changed={...s,snap:{...snap,plan:{tasks:[{id:'task-B',child_run_id:'child'}]}},jointHistory:{run:'root',total:3,pages}};
const changedHTML=timelinePanel(changed);
assert.match(changedHTML,/冲突/);assert.ok(!changedHTML.includes('child entry'));assert.ok(!changedHTML.includes('#history/child'));assert.ok(!changedHTML.includes('data-run="child"'));

// Unavailable/unverified receipts keep their issued text without derived access.
for(const override of [{source_status:'unavailable'},{source_status:'not_checked'},{source_status:undefined},{parent_run_id:'other'},{parent_run_id:undefined},{task_id:''}]){
  const issued={...receipt,...override,summary:'issued historical text'},before=JSON.stringify(issued);
  const html=renderExplorationDetail({...snap,child_reports:[issued]},'child-report:'+childReportKey(issued,true));
  assert.ok(!html.includes('data-action="recorded-action"'));assert.ok(!html.includes('data-hash='));
  for(const text of ['r2','same','issued historical text','pinned'])assert.ok(html.includes(text),text);
  assert.equal(JSON.stringify(issued),before);
}
for(const source_status of ['available','historical','changed']){
  const issued={...receipt,source_status,current:false,visit:1};
  const html=renderExplorationDetail({...snap,child_reports:[issued]},'child-report:'+childReportKey(issued,true));
  assert.match(html,/data-action="recorded-action"/);assert.match(html,/data-parent-run="root" data-parent-task="w2"/);
  assert.match(html,/历史 visit/);assert.match(html,/回执 visit 1/);
}

// Exercise the actual app dispatcher so a generated receipt cannot drop identity.
const app=fs.readFileSync(new URL('./static/app.js',import.meta.url),'utf8');
const actionBranch=app.slice(app.indexOf("  if(action==='recorded-action'){"),app.indexOf("  if(action==='events-page')"));
for(const rejected of [false,true]){
  let shown;
  const context={URLSearchParams,encodeURIComponent,detailRevision:0,navigation:1,state:{taskTab:'planner'},esc,recordedActionDetail,
    el:{dataset:{run:'child',request:'r2',call:'same',parentRun:'root',parentTask:'w2',visit:'1'}},action:'recorded-action',
    api:async path=>{const url=new URL(path,'http://fixture');assert.equal(url.searchParams.get('parent_run_id'),'root');assert.equal(url.searchParams.get('parent_task_id'),'w2');if(rejected)throw new Error('source identity mismatch');return {request_id:'r2',call_id:'same',result:{stdout:'correct source body',artifacts:[{hash,kind:'stdout'}]}}},
    showDetail:(title,body)=>{shown={title,body}}
  };
  await vm.runInNewContext('(async()=>{'+actionBranch+'})()',context);
  if(rejected){assert.equal(shown.title,'原始 Action 未读取');assert.ok(!shown.body.includes('correct source body'));assert.ok(!shown.body.includes('data-hash='))}
  else {assert.equal(shown.title,'原始 Action / CAS');assert.ok(shown.body.includes('correct source body'));assert.ok(shown.body.includes('data-hash='))}
}

// A raw-event deep link queries exactly N, preserving the normal paging path.
const loadSource=app.slice(app.indexOf('async function loadEventHistory('),app.indexOf('function showDetail('));
const revealSource=app.slice(app.indexOf('async function revealDeepLink('),app.indexOf('async function mutate('));
let eventPath;
const eventContext={URLSearchParams,Number,revision:1,navigation:1,detailRevision:0,state:{selected:'root',deepLink:{event:'3'},snap:{},eventsRaw:false,eventFilter:'tool_result',eventQuery:'old'},render(){},notice(){},document:{getElementById(){return null}},api:async path=>{eventPath=path;return {events:[{sequence:3}]}}};
await vm.runInNewContext(loadSource+revealSource+'revealDeepLink()',eventContext);
const selectedURL=new URL(eventPath,'http://fixture');
assert.equal(selectedURL.searchParams.get('event'),'3');assert.equal(selectedURL.searchParams.has('before'),false);assert.equal(selectedURL.searchParams.has('summary'),false);
