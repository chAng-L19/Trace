import assert from 'node:assert/strict';
import {createConversationHistory} from './static/conversation-history.js';
import {runWorkspace} from './static/workspace.js';

const page=(id,start,seq,phase)=>({
  projection:'activity',run:{id:'root',status:'running',event_seq:seq},current_phase:{phase},
  messages:[{id,role:'assistant',request_id:id,tool_calls:[{id:'same',name:'read',arguments:'{}'}]}],
  messages_page:{start,end:start+1,total:2,oldest:id,newest:id,has_more_before:start>0,has_more_after:start===0},
  requests:[{id}],responses:[{request_id:id}],events:[],
  actions:[{request_id:id,call_id:'same',name:'read',status:'result_ready',result:{stdout:id}}],
});
const state={selected:'root',historyDetail:true,taskTab:'activity',snap:page('new',1,3,'result_ready')};
const phase=()=>runWorkspace(state).match(/<p class="run-phase">([^<]*)<\/p>/)[1];
globalThis.document={querySelector:()=>null,querySelectorAll:()=>[]};
const history=createConversationHistory({state,render(){},api:async path=>path.includes('around=')?page('old',0,1,'waiting_tool'):page('new',1,4,'result_ready')});
assert.equal(await history.load({around:'old'}),true);
assert.equal(state.snap.historyWindow,true);
assert.deepEqual(state.snap.actions.map(a=>a.request_id),['old']);
assert.equal(phase(),'工具结果待提交','paging does not replace the workspace phase');
const next=page('new',1,4,'model');
next.requests.push({id:'next'});
state.snap=history.refresh(next,state.snap);
assert.equal(state.snap.messages[0].id,'old');
assert.equal(state.snap.actions[0].result.stdout,'old');
assert.match(phase(),/^模型请求在途/,'historical ready does not mask a new model request');
assert.equal(await history.latest(),true);
assert.equal(state.snap.historyWindow,false);
assert.equal(state.snap.messages[0].id,'new');
assert.match(phase(),/^模型请求在途/);
