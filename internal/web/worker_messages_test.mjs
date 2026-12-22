import assert from 'node:assert/strict';
import {runPhase} from './static/worker-progress.js';
import {when} from './static/ui.js';
import {workerActivity,workerPanel,workerSummary,workerMessageInput} from './static/workers.js';

const worker={id:'worker',run_id:'child',task_id:'task',status:'paused',cleanup_status:'completed'};
const help={id:'h1',from:'worker',to:'parent',kind:'help',content:'<script>alert(1)</script>',delivered:true};
const snap={workers:[worker],worker_messages:[help],worker_activity:[{worker_id:'worker',available:true,phase:'paused',cleanup_status:'completed',pending_messages:1,open_help_ids:['h1']}]};
let html=workerPanel(snap);
for(const text of ['已投递','尚无回复','尚未解决','name="reply_to"','value="h1"','name="content"','value="resolved"','不完成任务、不自动恢复 Worker','&lt;script&gt;'])assert.ok(html.includes(text),text);
assert.ok(!html.includes('<script>'));
const ids=[...html.matchAll(/\sid="([^"]+)"/g)].map(match=>match[1]);
assert.equal(new Set(ids).size,ids.length,'help input, labels and folded messages retain unique IDs');
assert.ok(!/name="content"[^>]*disabled/.test(html),'paused worker still accepts queued messages');
snap.worker_messages.push({id:'r1',from:'parent',to:'worker',kind:'reply',reply_to:'h1',content:'decision',delivered:false});
html=workerPanel(snap);
assert.match(html,/已有 1 条回复/);
assert.match(html,/尚未解决/);
assert.match(html,/待投递/);
snap.worker_messages.push({id:'foreign',from:'parent',to:'unrelated',kind:'resolved',reply_to:'h1',content:'unrelated'});
assert.match(workerPanel(snap),/尚未解决/,'wrong participants must not close a help');
snap.worker_messages.push({id:'done',from:'worker',to:'parent',kind:'resolved',reply_to:'h1',content:'confirmed',delivered:false});
html=workerPanel(snap);
assert.match(html,/已标记解决/);
assert.ok(!html.includes('id="worker-form-h1"'),'resolved help no longer offers close control');
assert.ok(html.includes('id="worker-form-worker"'),'general messages remain available');
const values={content:'real reply',kind:'reply',reply_to:'h1'},form={querySelector:selector=>({value:values[selector.split('"')[1]]})};
assert.deepEqual(workerMessageInput(form),values);
assert.deepEqual(workerMessageInput({querySelector:selector=>selector==='[name="content"]'?{value:'legacy'}:null}),{content:'legacy'});
const summary=workerSummary(snap);
for(const text of ['data-worker-activity','子 Worker','worker-refresh','data-id="child"'])assert.ok(summary.includes(text),text);
assert.doesNotMatch(summary,/<details[^>]*\bopen\b/,'subworkers start collapsed');
assert.match(html,/<details class="process-message" id="worker-process-message-h1">/);
assert.match(workerActivity({available:false,phase:'unavailable',cleanup_status:'completed'}),/状态来源不可用/);
assert.match(workerActivity({available:false,phase:'unavailable'}),/本 Worker 显式预算 未知/);
assert.match(workerActivity({available:true,phase:'tool',tools:['<tool>'],cleanup_status:'pending',budget_remaining_seconds:12}),/&lt;tool&gt;/);
assert.match(workerActivity({available:true,phase:'paused',last_model_response:'0001-01-01T00:00:00Z'}),/尚无记录/);
const calls=workerActivity({available:true,phase:'tool',open_help_total:85,open_help_ids:['one'],call_total:2,calls:[{call_id:'<call>',name:'exec',status:'uncertain',worker_status:'timed_out',timeout_seconds:300,outcome_uncertain:true,cleanup_error:'<live process>'}]});
assert.match(calls,/未解决求助 85/);
assert.match(calls,/&lt;call&gt;/);
assert.match(calls,/单工具上限 300 秒/);
assert.match(calls,/结果不确定/);
assert.match(calls,/清理未确认：&lt;live process&gt;/);
assert.doesNotMatch(calls,/<live process>/);
assert.equal(workerSummary({workers:[]}), '');

// Activity can retain only a subset of direct children. Never hide the tree
// just because every settled worker was omitted from the activity cards.
{
  const parent={workers:[],totals:{workers:2}};
  assert.match(workerSummary(parent),/整树进度尚未读取/);
  assert.match(workerSummary({...parent,worker_tree:[]}),/没有后代记录/);
  const observed='2026-12-19T18:00:00Z',activity='2026-12-19T17:00:00Z',progress='2026-12-19T16:00:00Z',updated='2026-12-19T17:30:00Z';
  const lead={worker_id:'same',source_run_id:'lead',parent_run_id:'root',task_id:'parent task',path:['root','lead'],parent_visit:0,available:true,phase:'tool',run_status:'running',waiting_for_workers:true,source_event_sequence:0,pending_messages:0,open_help_total:0};
  const leaf={...lead,source_run_id:'leaf',parent_run_id:'lead',task_id:'<leaf>',path:['root','lead','leaf'],parent_visit:2,source_settlement_visit:3,waiting_for_workers:false,phase:'model',source_event_sequence:27,pending_messages:1,open_help_total:3,last_activity_at:activity,last_progress_at:progress,updated_at:updated,thinking:'NOT_FOR_DISPLAY'};
  const unavailable={source_run_id:'other',worker_id:'unreadable',parent_run_id:'root',task_id:'<missing>',path:['root','other'],visit:1,available:false,phase:'unavailable'};
  const tree=workerSummary({...parent,worker_tree:[lead,leaf,unavailable],workerTreeReadAt:observed});
  assert.ok(tree.includes('页面观察时间 '+when(observed)));
  assert.match(tree,/第 1 层[\s\S]*等待子任务进展或新输入[\s\S]*第 2 层[\s\S]*模型请求在途/);
  assert.match(tree,/root → lead → leaf/);assert.match(tree,/父运行 <code>lead<\/code>/);
  assert.match(tree,/实质进展<\/dt><dd>未知/,'activity is never substituted for missing progress');
  assert.match(tree,/父登记访次 2/);assert.match(tree,/来源事件 #0</);assert.match(tree,/来源事件 #27</);
  for(const [name,at] of [['最近活动',activity],['实质进展',progress],['来源更新',updated]])assert.ok(tree.includes(`${name}</dt><dd>${when(at)}</dd>`));
  assert.match(tree,/待投递 1 · 未解决求助 3/);
  assert.match(tree,/最近来源结算访次 3/);assert.match(tree,/来源结算已超过父登记，访次关联未知/);
  assert.match(workerSummary({...parent,worker_tree:[{...leaf,phase:'result_ready'}]}),/工具结果待提交/);
  assert.deepEqual([...tree.matchAll(/data-action="select" data-id="([^"]+)"/g)].map(match=>match[1]),['lead','leaf']);
  assert.match(tree,/状态来源不可用[\s\S]*登记引用 Run <code>other<\/code>/);
  assert.doesNotMatch(tree,/NOT_FOR_DISPLAY|<leaf>|<missing>|data-id="other"|worker-cancel|<form/);
  assert.match(tree,/&lt;leaf&gt;/);assert.match(tree,/&lt;missing&gt;/);
  const paused={...leaf,phase:'paused',run_status:'paused',waiting_for_input:true};
  assert.match(workerSummary({...parent,worker_tree:[paused]}),/等待输入 · 已暂停/);
  assert.doesNotMatch(workerSummary({...parent,worker_tree:[{...paused,waiting_for_input:false}]}),/等待输入/);
  const missing={workers:[worker],worker_activity:[{worker_id:worker.id,available:false,phase:'unavailable'}]};
  assert.doesNotMatch(workerSummary(missing),/data-id="child"/);
  assert.doesNotMatch(workerPanel(missing),/data-id="child"/);
}
{
  const run={status:'running'};
  assert.match(runPhase(run,{phase:'model'}),/模型请求在途/);
  assert.equal(runPhase(run),'运行中');
  assert.match(runPhase(run,{phase:'tool',waiting_for_workers:true,tools:['read']}),/等待子任务进展或新输入.*工具执行 · read/);
  assert.equal(runPhase({status:'waiting_tool'},{phase:'result_ready'}),'工具结果待提交');
  assert.match(runPhase({status:'paused',pause_reason:'waiting_input:private'}),/^已暂停 · 等待输入$/);
  assert.doesNotMatch(runPhase({status:'paused'},{phase:'tool',waiting_for_workers:true}),/等待输入|等待子任务/);
  assert.match(runPhase({...run,execution_active:false},{phase:'model'}),/当前未在工作台运行/);
}
{
  const direct={...worker,status:'running'};
  const row={worker_id:worker.id,run_id:'child',available:true,phase:'tool',tools:['worker_wait'],call_total:21,
    calls:Array.from({length:20},(_,i)=>({name:'worker_wait',call_id:'call'+i,status:'result_ready'}))};
  const source={worker_id:worker.id,task_id:worker.task_id,source_run_id:'child',parent_run_id:'root',path:['root','child'],available:true,phase:'model',run_status:'running'};
  const parent={run:{id:'root'},workers:[direct],worker_activity:[row]};
  const model={...parent,worker_tree:[source]};
  const both=workerSummary(model);
  assert.equal(both.match(/模型请求在途/g)?.length,2,'tree and direct card agree');
  for(const html of [both,workerPanel(model)]){
    assert.match(html,/模型请求在途 · 清理/);
    assert.match(html,/调用记录 · 21[\s\S]*结果已记录/);
    assert.doesNotMatch(html,/工具执行|结果待提交|等待子任务/);
  }
  const ready=workerSummary({...parent,worker_tree:[{...source,phase:'result_ready',run_status:'waiting_tool'}]});
  assert.equal(ready.match(/工具结果待提交/g)?.length,2);
  assert.doesNotMatch(ready,/等待工具结果|工具执行|等待子任务/);
  const waiting=workerSummary({...parent,worker_tree:[{...source,phase:'tool',waiting_for_workers:true}]});
  assert.equal(waiting.match(/等待子任务进展或新输入/g)?.length,2,'the live wait is outside the 20-call preview');
  for(const nodes of [undefined,[{...source,available:false}],[{...source,source_run_id:'other'}],[{...source,task_id:'other'}],
    [{...source,parent_run_id:'other',path:['root','other','child']}],[{...source,worker_id:'other'}]]){
    const card=workerPanel({...parent,worker_tree:nodes});
    assert.match(card,/工具调用记录 · worker_wait/);
    assert.doesNotMatch(card,/模型请求在途|工具执行|结果待提交|等待子任务/);
  }
  assert.equal(row.phase,'tool');assert.equal(row.calls[0].status,'result_ready');
}

// Count data visits, not elapsed time: thousands of legacy and correlated
// messages must use a bounded number of full-array passes, with no help view
// supplied by the server. Stop a quadratic regression before it scans millions.
const history=[];
for(let i=0;i<600;i++){
  const id='history-help-'+i;
  history.push(
    {id,from:'worker',to:'parent',kind:'help',content:'request '+i,delivered:true},
    {id:'history-reply-a-'+i,from:'parent',to:'worker',kind:'reply',reply_to:id,content:'reverse reply'},
    {id:'history-reply-b-'+i,from:'worker',to:'parent',kind:'reply',reply_to:id,content:'same reply'},
    {id:'history-foreign-'+i,from:'parent',to:'sibling',kind:'resolved',reply_to:id,content:'unrelated'},
    {id:'history-first-'+i,from:'parent',to:'worker',kind:'resolved',reply_to:id,content:'first resolution'},
    {id:'history-later-'+i,from:'worker',to:'parent',kind:'resolved',reply_to:id,content:'later resolution'},
    {id:'history-legacy-'+i,from:'worker',to:'parent',content:'legacy'}
  );
}
let visits=0,relationReads=0;
const counted=history.map(message=>new Proxy(message,{get(target,key,receiver){
  if(key==='reply_to'){
    relationReads++;
    assert.ok(relationReads<=history.length*5,'repeated per-message relation scans');
  }
  return Reflect.get(target,key,receiver);
}}));
const observed=new Proxy(counted,{get(target,key,receiver){
  if(typeof key==='string'&&key!==''&&String(Number(key))===key){
    visits++;
    assert.ok(visits<=history.length*3,'more than three complete message passes');
  }
  return Reflect.get(target,key,receiver);
}});
const historyHTML=workerPanel({workers:[worker],worker_messages:observed});
assert.equal(visits,history.length*2,'one index pass and one ordered render pass');
assert.ok(relationReads<=history.length*4,'relation field work remains linear');
const renderedIDs=[...historyHTML.matchAll(/<article class="message" id="worker-msg-([^"]+)">/g)].map(match=>match[1]);
assert.deepEqual(renderedIDs,history.map(message=>message.id),'durable message order is preserved');
for(const i of [0,299,599]){
  const start=historyHTML.indexOf('id="worker-msg-history-help-'+i+'"');
  const card=historyHTML.slice(start,historyHTML.indexOf('</article>',start));
  assert.match(card,/已有 2 条回复/);
  assert.match(card,/已标记解决/);
  assert.ok(card.includes('history-first-'+i),'first matching resolution wins');
  assert.ok(!card.includes('history-foreign-'+i)&&!card.includes('history-later-'+i),'unrelated or later resolution must not replace first');
}
const collisionHTML=workerPanel({workers:[],worker_messages:[
  {id:'pair',from:'a|b',to:'c',kind:'help',content:'unresolved pair'},
  {id:'wrong-pair',from:'a',to:'b|c',kind:'resolved',reply_to:'pair',content:'different pair'},
  {id:'before-help',from:'right',to:'left',kind:'reply',reply_to:'out-of-order',content:'prior reply'},
  {id:'out-of-order',from:'left',to:'right',kind:'help',content:'later help'}
]});
assert.match(collisionHTML,/尚无回复 · 尚未解决/,'participant-key delimiters must not collide');
assert.match(collisionHTML,/已有 1 条回复 · 尚未解决/,'index includes relations before their help');
console.log('worker help correlation and read-only activity UI passed');
