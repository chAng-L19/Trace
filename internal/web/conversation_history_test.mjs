import assert from 'node:assert/strict';
import {boundedCache,captureScroll,restoreScroll} from './static/interactions.js';
import {createConversationHistory} from './static/conversation-history.js';
import {conversation,conversationPagination,conversationPreview,messageCallRecords} from './static/conversation.js';
import {artifactRows,artifactsPanel} from './static/workspace.js';

let visibleState,scrollTop=0,panePresent=true;
const listeners=new Map();
const pane={
  addEventListener(name,handler){listeners.set(name,handler)},
  dataset:{scroll:'conversation'},get scrollTop(){return scrollTop},set scrollTop(value){scrollTop=Math.max(0,Math.min(value,this.scrollHeight-this.clientHeight))},scrollLeft:0,clientHeight:300,style:{},
  get scrollHeight(){return (visibleState?.snap?.messages?.length||0)*30},
  getBoundingClientRect(){return {top:100,left:0}},
  querySelectorAll(){return (visibleState?.snap?.messages||[]).map((message,index)=>({dataset:{messageId:message.id},getBoundingClientRect:()=>({top:100+index*30-pane.scrollTop,bottom:130+index*30-pane.scrollTop})}))}
};
globalThis.document={querySelector:()=>panePresent?pane:null};
const snapshot=(id,start=0,total=200,sequence=50000)=>{
  const end=Math.min(total,start+40);
  return {run:{id,event_seq:sequence},messages:Array.from({length:end-start},(_,index)=>({id:'m'+(start+index),role:'assistant',request_id:'r'+(start+index),content:'body'})),messages_page:{start,end,total,oldest:start<end?'m'+start:'',newest:start<end?'m'+(end-1):'',has_more_before:start>0,has_more_after:end<total},actions:[],requests:[],responses:[],events:[]};
};
function harness(state){
  visibleState=state;const calls=[];
  const history=createConversationHistory({state,render(){},api:(path,method,body,options)=>new Promise((resolve,reject)=>calls.push({path,options,resolve,reject}))});
  return {history,calls};
}

const state={selected:'a',historyDetail:true,taskTab:'activity',snap:snapshot('a',80)};
pane.scrollTop=0;
const {history,calls}=harness(state);
const upward=history.onScroll(-1);assert.equal(calls.length,1,'a user upward edge requests one bounded page');
assert.match(calls[0].path,/limit=40&before=m80/);
const duplicate=history.load({before:'m80'});assert.equal(upward,duplicate,'same cursor is single-flight');
calls[0].resolve(snapshot('a',40));await upward;
assert.equal(state.snap.messages.length,80);assert.equal(state.snap.messages_page.start,40);
assert.equal(state.snap.messages[40].id,'m80');assert.equal(pane.scrollTop,1200,'the first visible message stays at the same viewport offset after prepend');
pane.scrollTop=0;const nextOlder=history.onScroll(-1);calls[1].resolve(snapshot('a',0));await nextOlder;
assert.equal(state.snap.messages_page.start,0);assert.equal(state.snap.messages_page.has_more_before,false);
assert.equal(state.snap.messages_page.has_more_after,true);
assert.equal(conversationPagination(state.snap.messages_page,{}).includes('messages-page'),false,'history has no manual page controls');

const slidingState={selected:'sliding',historyDetail:true,taskTab:'activity',snap:snapshot('sliding',160,240)};
const sliding=harness(slidingState);
for(const start of [120,80,40,0]){
  pane.scrollTop=0;
  const request=sliding.history.load({before:slidingState.snap.messages_page.oldest});
  const call=sliding.calls.at(-1);call.resolve(snapshot('sliding',start,240));await request;
}
assert.equal(slidingState.snap.messages.length,160,'the reader window stays bounded to four existing backend pages');
assert.equal(slidingState.snap.messages_page.start,0);assert.equal(slidingState.snap.messages_page.end,160);assert.equal(slidingState.snap.messages_page.has_more_after,true);
pane.scrollTop=pane.scrollHeight-pane.clientHeight;
const newer=sliding.history.load({after:slidingState.snap.messages_page.newest});
sliding.calls.at(-1).resolve(snapshot('sliding',160,240));await newer;
assert.equal(slidingState.snap.messages.length,160);assert.equal(slidingState.snap.messages_page.start,40);assert.equal(slidingState.snap.messages_page.end,200);
const latest=sliding.history.latest();sliding.calls.at(-1).resolve(snapshot('sliding',200,240));await latest;
assert.equal(slidingState.snap.historyWindow,false,'latest exits the frozen window');
assert.equal(pane.scrollTop,pane.scrollHeight-pane.clientHeight,'latest explicitly resumes bottom follow');
const frozen=slidingState.snap.messages;slidingState.snap.historyWindow=true;
const refreshed=sliding.history.refresh(snapshot('sliding',200,240,50010),slidingState.snap);
assert.equal(refreshed.messages,frozen,'SSE refresh reuses the bounded message array');
assert.equal(refreshed.messages_page.has_more_after,false);

// Scrolling history must not turn the full files projection into a chat page.
{
  const state={selected:'files',historyDetail:true,taskTab:'activity',snap:snapshot('files',160)};
  const {history,calls}=harness(state);pane.scrollTop=0;
  const older=history.onScroll(-1);calls[0].resolve(snapshot('files',120));await older;
  assert.equal(state.snap.historyWindow,true);
  assert.ok(!state.snap.messages.some(m=>m.request_id==='r2'));
  const bookmark=state.messageCursor;
  const late=history.load({before:'m120'});
  state.taskTab='artifacts';panePresent=false;
  for(const seq of [50001,50002]){
    const full=snapshot('files',160,200,seq);
    full.actions=[{request_id:'r2',call_id:'c2',name:'export',status:'completed',result:{artifacts:[{kind:'file',name:'early.txt',hash:'file-hash',bytes:12}]}}];
    full.requests=[{id:'r2'},{id:'r199'}];full.responses=[{request_id:'r2'},{request_id:'r199'}];
    const expected=structuredClone(full);
    state.snap=history.refresh(full,state.snap);
    if(seq===50001){calls[1].resolve(snapshot('files',80));assert.equal(await late,false)}
    assert.deepEqual(state.snap,expected,'neither initial files read nor live refresh may filter workspace records');
    assert.deepEqual(artifactRows(state.snap).map(row=>row.request_id),['r2']);
    const panel=artifactsPanel(state.snap);
    assert.match(panel,/early\.txt/);assert.ok(panel.includes('/api/artifacts/file-hash/download'));
    history.remember();assert.deepEqual(state.messageCursor,bookmark);
  }
  panePresent=true;
}

const raceState={selected:'a',historyDetail:true,taskTab:'activity',snap:snapshot('a',160)};
const race=harness(raceState),stale=race.history.load({around:'m40'},'start');
race.history.cancel();raceState.selected='b';raceState.snap=snapshot('b',160);const bRequest=race.history.load({before:'m160'});
race.history.cancel();raceState.selected='a';raceState.snap=snapshot('a',160);const aba=race.history.load({before:'m160'});
race.calls[0].resolve(snapshot('a',20));await stale;assert.equal(raceState.snap.messages[0].id,'m160','old A response arriving after A→B→A is rejected by epoch, not run identity');
race.calls[1].resolve(snapshot('b',20));await bRequest;assert.equal(raceState.snap.messages[0].id,'m160','late B cannot overwrite the returning run');
race.calls[2].resolve(snapshot('a',120));await aba;assert.equal(raceState.snap.messages_page.start,120);

const failedState={selected:'fail',historyDetail:true,taskTab:'activity',snap:snapshot('fail',160)};
const failed=harness(failedState);
const failure=failed.history.load({before:'m160'});failed.calls[0].reject(new Error('fixture network failure'));
await assert.rejects(failure,/fixture network failure/);
assert.equal(failed.calls.length,1);assert.equal(failed.calls[0].options.signal.aborted,false);
assert.equal(failedState.messagesError,'fixture network failure');
assert.deepEqual(failedState.messageRetry,{query:{before:'m160'},position:'preserve'});
assert.equal(await failed.history.onScroll(-1),false);assert.equal(failed.calls.length,1,'a failed scroll request waits for explicit retry');
const retry=failed.history.load(failedState.messageRetry.query,failedState.messageRetry.position);
failed.calls[1].resolve(snapshot('fail',120));await retry;
assert.equal(failedState.messagesError,'');assert.equal(failedState.messageRetry,null);

const movedState={selected:'moved',historyDetail:true,taskTab:'activity',snap:snapshot('moved',80)};
movedState.snap.actions=[{request_id:'r80',call_id:'old-output',status:'completed',result:{stdout:'retained output'}}];
movedState.snap.requests=[{id:'r80',body:'retained request'}];
const moved=harness(movedState);pane.scrollTop=0;
const inflight=moved.history.load({before:'m80'});pane.scrollTop=300;
const older=snapshot('moved',40);older.actions=[{request_id:'r40',call_id:'older-output',status:'completed',result:{stdout:'older output'}}];
moved.calls[0].resolve(older);await inflight;
assert.equal(pane.scrollTop,1500,'commit preserves the reader movement made while history was in flight');
assert.deepEqual(movedState.snap.actions.map(action=>action.call_id).sort(),['old-output','older-output']);
assert.equal(movedState.snap.requests[0].id,'r80','prepending keeps the rendered completed call and request');

const disjointState={selected:'jump',historyDetail:true,taskTab:'activity',snap:snapshot('jump',0,240)};
disjointState.snap.historyWindow=true;const jump=harness(disjointState);
const jumpRequest=jump.history.latest();jump.calls[0].resolve(snapshot('jump',200,240));await jumpRequest;
assert.equal(disjointState.snap.messages.length,40,'latest replaces a disjoint old window rather than bridging an unrequested gap');
assert.equal(disjointState.snap.messages_page.oldest,'m200');assert.equal(disjointState.snap.messages_page.has_more_after,false);


// A committed final message may overtake an already-generated latest response.
const overtakenState={selected:'overtaken',historyDetail:true,taskTab:'activity',snap:snapshot('overtaken',40)};
overtakenState.snap.historyWindow=true;const overtaken=harness(overtakenState);
const readLatest=overtaken.history.latest();
overtakenState.snap=overtaken.history.refresh(snapshot('overtaken',161,201,50010),overtakenState.snap);
overtaken.calls[0].resolve(snapshot('overtaken',160,200,50000));await Promise.resolve();
assert.equal(overtaken.calls.length,2,'a known-dirty latest page is re-read instead of erasing the accepted final message count');
assert.equal(overtakenState.snap.messages_page.total,201);
overtaken.calls[1].resolve(snapshot('overtaken',161,201,50010));await readLatest;
assert.equal(overtakenState.snap.messages.at(-1).id,'m200');assert.equal(overtakenState.snap.historyWindow,false);

const stillStaleState={selected:'still-stale',historyDetail:true,taskTab:'activity',snap:snapshot('still-stale',160,200)};
stillStaleState.snap.historyWindow=true;const stillStale=harness(stillStaleState),staleLatest=stillStale.history.latest();
stillStaleState.snap=stillStale.history.refresh(snapshot('still-stale',161,201,50010),stillStaleState.snap);
stillStale.calls[0].resolve(snapshot('still-stale',160,200,50000));await Promise.resolve();
stillStale.calls[1].resolve(snapshot('still-stale',160,200,50000));await staleLatest;
assert.equal(stillStaleState.messagesError,'消息仍在更新，请重试加载最新历史');
assert.deepEqual(stillStaleState.messageRetry,{query:{},position:'end'},'a still-stale latest response exposes the existing explicit retry');
assert.equal(stillStaleState.snap.messages_page.total,201,'stale retries never roll back the accepted message count');
const currentRetry=stillStale.history.load(stillStaleState.messageRetry.query,stillStaleState.messageRetry.position);
stillStale.calls[2].resolve(snapshot('still-stale',161,201,50010));await currentRetry;
assert.equal(stillStaleState.snap.messages.at(-1).id,'m200');assert.equal(stillStaleState.messagesError,'');

function fullWindow(id,start,total=320){
 const snap=snapshot(id,start,total);snap.messages=Array.from({length:160},(_,index)=>({id:'m'+(start+index),role:'assistant',request_id:'r'+(start+index),content:'body'}));
 Object.assign(snap.messages_page,{end:start+160,newest:'m'+(start+159),has_more_after:start+160<total});snap.historyWindow=true;return snap;
}
const fullState={selected:'full',historyDetail:true,taskTab:'activity',snap:fullWindow('full',80)},full=harness(fullState);
pane.scrollTop=0;const fullBefore=full.history.load({before:'m80'});pane.scrollTop=3900;
full.calls[0].resolve(snapshot('full',40,320));await fullBefore;
assert.equal(fullState.snap.messages.length,160);assert.equal(fullState.snap.messages[Math.floor(pane.scrollTop/30)].id,'m210','full-window prepend retains the viewport moved to the other edge during flight');
const reverseState={selected:'reverse',historyDetail:true,taskTab:'activity',snap:fullWindow('reverse',0)},reverse=harness(reverseState);
pane.scrollTop=4500;const fullAfter=reverse.history.load({after:'m159'});pane.scrollTop=150;
reverse.calls[0].resolve(snapshot('reverse',160,320));await fullAfter;
assert.equal(reverseState.snap.messages[Math.floor(pane.scrollTop/30)].id,'m5','full-window append retains a reader who moved upward during flight');

const foldedState={selected:'folded',historyDetail:true,taskTab:'activity',snap:fullWindow('folded',80)};
const folded=harness(foldedState),ordinaryAnchors=pane.querySelectorAll;
const foldedGroup={dataset:{toolKey:'r80:c80'},getBoundingClientRect:()=>({top:100,bottom:130})};
const foldedChild={dataset:{toolKey:'r80:c81'},getBoundingClientRect:()=>({top:0,bottom:0}),parentElement:{closest:()=>foldedGroup}};
pane.querySelectorAll=()=>[foldedGroup,foldedChild];pane.scrollTop=0;
const foldedOlder=folded.history.onScroll(-1);assert.match(folded.calls[0].path,/before=m80/);
folded.calls[0].resolve(snapshot('folded',40,320));await foldedOlder;
assert.equal(foldedState.snap.messages_page.oldest,'m40','a folded group at the reader edge still admits the older page');
pane.scrollTop=0;const foldedOlderAgain=folded.history.onScroll(-1);
assert.match(folded.calls[1].path,/before=m40/,'the next edge load advances its cursor instead of repeating the folded group page');
folded.calls[1].resolve(snapshot('folded',0,320));await foldedOlderAgain;
pane.querySelectorAll=ordinaryAnchors;

const returningState={selected:'return',historyDetail:true,taskTab:'activity',snap:fullWindow('return',0)},returning=harness(returningState);
pane.scrollTop=150;returning.history.remember();assert.deepEqual(returningState.messageCursor,{around:'m5'},'save the actual reader, not the window midpoint');
returningState.snap=snapshot('return',280,320);const returnRead=returning.history.load(returningState.messageCursor,'restore');
returning.calls[0].resolve(snapshot('return',0,320));await returnRead;
assert.equal(returningState.snap.messages[Math.floor(pane.scrollTop/30)].id,'m5','restored bounded page contains the saved visual anchor');

const liveState={selected:'live',historyDetail:true,taskTab:'activity',snap:snapshot('live',160,200,50010)};
liveState.snap.historyWindow=true;liveState.snap.requests=[{id:'streaming',purpose:'conversation'}];liveState.snap.events=[{sequence:50001,type:'model_stream',data:{request_id:'streaming',delta:{kind:'text',text:'still streaming'}}}];
const live=harness(liveState),liveRead=live.history.latest();live.calls[0].resolve(snapshot('live',160,200,50000));await liveRead;
assert.equal(liveState.snap.requests.at(-1).id,'streaming','latest model request survives before its assistant message is archived');
assert.match(conversation(liveState.snap),/still streaming/);
liveState.snap.events.push({sequence:50011,type:'model_stream',data:{request_id:'streaming',delta:{kind:'text',text:' continued'}}});
assert.match(conversation(liveState.snap),/still streaming continued/,'later deltas retain the same streaming request owner');

const locatorState={selected:'locator',historyDetail:true,taskTab:'activity',snap:snapshot('locator',160)},locator=harness(locatorState);
const locatorRead=locator.history.load({request:'not-yet-archived'},'start');locator.calls[0].reject(Object.assign(new Error('no assistant message'),{status:404}));
await assert.rejects(locatorRead,{status:404});assert.equal(locatorState.messagesError,'');assert.equal(locatorState.messageRetry,null,'valid request detail fallback must not poison scrolling');
pane.scrollTop=0;const locatorOlder=locator.history.onScroll(-1);assert.equal(locator.calls.length,2);locator.calls[1].resolve(snapshot('locator',120));await locatorOlder;

const touchState={selected:'touch',historyDetail:true,taskTab:'activity',snap:snapshot('touch',40,80)},touch=harness(touchState);
pane.clientHeight=1500;pane.scrollTop=0;touch.history.bind();const touchTarget={closest:()=>pane};
listeners.get('touchstart')({touches:[{clientY:100}],target:touchTarget});listeners.get('touchmove')({touches:[{clientY:160}],target:touchTarget});
assert.equal(touch.calls.length,1,'short collapsed pages still load on a touch gesture without native movement');
const touchPending=touch.history.load({before:'m40'});touch.calls[0].resolve(snapshot('touch',0,80));await touchPending;pane.clientHeight=300;

const toolPane={dataset:{scroll:'conversation'},scrollTop:300,scrollLeft:0,scrollHeight:1000,clientHeight:300,style:{},getBoundingClientRect:()=>({top:100})};
const group={dataset:{toolKey:'A'},getBoundingClientRect:()=>({top:700-toolPane.scrollTop,bottom:730-toolPane.scrollTop})};
const hiddenTool={dataset:{toolKey:'B'},getBoundingClientRect:()=>({top:0,bottom:0}),parentElement:{closest:()=>group}};
toolPane.querySelectorAll=()=>[group,hiddenTool];restoreScroll(toolPane,{top:300,left:0,follow:false,tool:'B',offset:0});
assert.equal(toolPane.scrollTop,600,'a call folded into a new cross-page group restores to the visible group, not a zero-size child');
assert.equal(captureScroll(toolPane,true).tool,'A');

const savedCursorState={selected:'saved-cursor',historyDetail:true,taskTab:'assets',snap:fullWindow('saved-cursor',0)};
savedCursorState.messageCursor={around:'m5'};savedCursorState.messageAnchor={id:'m5',offset:6,follow:false};
const savedCursor=harness(savedCursorState);panePresent=false;savedCursor.history.remember();panePresent=true;
assert.deepEqual(savedCursorState.messageCursor,{around:'m5'},'switching from a tab without a reader preserves the last real history cursor');
assert.equal(savedCursorState.messageAnchor.id,'m5');

const tabReturnState={selected:'tab-return',historyDetail:true,taskTab:'activity',snap:fullWindow('tab-return',0)};
const tabReturn=harness(tabReturnState);pane.scrollTop=150;tabReturn.history.remember();
const tabBookmark=tabReturnState.messageCursor;tabReturnState.taskTab='assets';panePresent=false;
const assetsProjection=snapshot('tab-return',160,320);assetsProjection.projection='assets';
tabReturnState.snap=assetsProjection;
assert.equal(tabReturn.history.refresh(assetsProjection,fullWindow('tab-return',0)),assetsProjection,'asset refresh leaves the saved conversation view untouched');
tabReturnState.taskTab='activity';panePresent=true;tabReturnState.snap=snapshot('tab-return',280,320);
const resume=tabReturn.history.load(tabBookmark,'restore');
assert.match(tabReturn.calls[0].path,/around=m5/,'returning to activity requests the last reader neighborhood');
tabReturn.calls[0].resolve(snapshot('tab-return',0,320));await resume;
assert.equal(tabReturnState.snap.messages[Math.floor(pane.scrollTop/30)].id,'m5','returning from another workspace restores the reader anchor');

const paged={...snapshot('render',40),actions:Array.from({length:10000},(_,index)=>({request_id:'r'+index,call_id:'c'+index,status:'completed',result:{stdout:'output'}}))};
const html=conversation(paged);assert.equal((html.match(/class="message assistant"/g)||[]).length,40);
assert.ok((html.match(/tool-disclosure/g)||[]).length<=41,'DOM tool count is bounded by message window, not action history');
const reply={id:'reply',role:'tool',request_id:'new',tool_call_id:'shared',content:'new result'};
const records=messageCallRecords({messages:[reply],actions:[{call_id:'shared',request_id:'old'},{call_id:'shared',request_id:'new'}]});
assert.equal(records[0].action.request_id,'new','page-start tool reply keeps stable request identity');
assert.equal(boundedCache(1).size,0);
console.log('Message window: bounded bidirectional paging, anchor preservation, latest follow, SSE reuse, single-flight, ABA and retry state passed.');
