import {captureScroll,restoreScroll,readerDirection} from './interactions.js';
import {callKey,messageCallRecords} from './conversation.js';

// ARTEX dd57f6b chat/page.tsx:669-688 prepends an older page without moving
// the reader. Trace retains its existing immutable cursors and bounded window.
const PAGE_SIZE=40,WINDOW_LIMIT=160,EDGE_PIXELS=72;
const actionKey=action=>JSON.stringify([action.request_id,action.call_id]);
const requestKey=row=>row.request_id||row.id;
const activeAction=action=>!action.result||action.status==='uncertain';
function anchorMessage(current,saved,end=false){
  const id=end?saved.endId:saved.id,tool=end?saved.endTool:saved.tool;
  if(id)return id;
  return tool?messageCallRecords(current).find(record=>callKey(record.action)===tool)?.message.id:undefined;
}

function mergeRecords(current,page,messages,keepOutput=false){
  const requests=new Set(messages.map(message=>message.request_id).filter(Boolean));
  const actions=new Map((current.actions||[]).map(action=>[actionKey(action),action]));
  for(const action of page.actions||[]){
    const key=actionKey(action),prior=actions.get(key);
    if(!prior){actions.set(key,action);continue}
    const latest=current.run.event_seq>page.run.event_seq&&(prior.result||!action.result)?prior:action;
    actions.set(key,keepOutput&&prior.result&&latest.result?{...latest,result:{...latest.result,stdout:prior.result.stdout,stderr:prior.result.stderr}}:latest);
  }
  for(const action of actions.values())if(activeAction(action))requests.add(action.request_id);
  const freshest=current.run.event_seq>page.run.event_seq?current:page;
  const records={actions:[...actions.values()].filter(action=>requests.has(action.request_id)||activeAction(action))};
  for(const field of ['requests','responses']){
    const rows=new Map((current[field]||[]).map(row=>[requestKey(row),row]));
    for(const row of page[field]||[])if(!rows.has(requestKey(row))||current.run.event_seq<=page.run.event_seq)rows.set(requestKey(row),row);
    const latest=requestKey((freshest[field]||[]).at(-1)||{});
    records[field]=[...rows.values()].filter(row=>requests.has(requestKey(row))||requestKey(row)===latest);
    // Keep the newest model identity last, including a request still streaming.
    const index=records[field].findIndex(row=>requestKey(row)===latest);
    if(index>=0)records[field].push(...records[field].splice(index,1));
  }
  return records;
}

function atEdge(el,direction){
  return (direction==='before'?el.scrollTop:el.scrollHeight-el.scrollTop-el.clientHeight)<=EDGE_PIXELS;
}

function mergeMessages(current,page,direction,saved,reader){
  const previous=current.messages_page,incoming=page.messages_page;
  if(!previous||incoming.start>previous.end||previous.start>incoming.end)return {messages:page.messages,messages_page:incoming};
  const entries=new Map();
  const sources=current.run.event_seq>page.run.event_seq?[[page.messages,incoming],[current.messages,previous]]:[[current.messages,previous],[page.messages,incoming]];
  for(const [messages,meta] of sources)messages.forEach((message,index)=>entries.set(message.id,{message,position:meta.start+index}));
  let rows=[...entries.values()].sort((a,b)=>a.position-b.position);
  let first=direction==='before'?0:Math.max(0,rows.length-WINDOW_LIMIT);
  // A collapsed tool group can represent the entire window with its first
  // call. At the requested edge admit the incoming page, not that old key.
  // If the reader moved away during the GET, keep the new viewport instead.
  if(rows.length>WINDOW_LIMIT&&reader&&!atEdge(reader,direction)){
    const startID=anchorMessage(current,saved),endID=anchorMessage(current,saved,true);
    const firstVisible=rows.findIndex(row=>row.message.id===startID);
    const lastVisible=rows.findIndex(row=>row.message.id===endID);
    if(firstVisible>=0)first=Math.min(first,firstVisible);
    first=Math.max(first,(lastVisible>=0?lastVisible:firstVisible)-WINDOW_LIMIT+1);
  }
  rows=rows.slice(first,first+WINDOW_LIMIT);
  const start=rows[0]?.position??incoming.start,end=rows.length?rows.at(-1).position+1:incoming.end,total=Math.max(previous.total,incoming.total);
  return {messages:rows.map(row=>row.message),messages_page:{...incoming,start,end,total,oldest:rows[0]?.message.id||'',newest:rows.at(-1)?.message.id||'',has_more_before:start>0,has_more_after:end<total}};
}

export function createConversationHistory({state,api,render}){
  let epoch=0,controller,pending,boundPane;
  const pane=()=>document.querySelector('[data-scroll="conversation"]');
  const anchor=()=>{const el=pane();return el?captureScroll(el,true):{top:0,left:0,follow:false}};
  const activity=()=>(state.taskTab||'activity')==='activity';
  function clearBookmark(){state.messageCursor=null;state.messageAnchor=null}
  function remember(current=state.snap,saved=anchor()){
    // A different tab has no reader. Its workspace must not overwrite the
    // last bookmark when selectRun saves the view for this run.
    if(!activity()||!current?.historyWindow||!pane())return;
    const id=anchorMessage(current,saved)||current.messages[Math.floor(current.messages.length/2)]?.id;
    if(!id)return;
    state.messageCursor={around:id};
    state.messageAnchor=saved.id||saved.tool?saved:null;
  }
  function cancel(){epoch++;controller?.abort();controller=null;pending=null;state.messagesLoading=false;state.messagesError='';state.messageRetry=null}
  function refresh(next,previous){
    // ARTEX dd57f6b files-tab.tsx:58-75 keeps the file listing independent
    // of chat pagination. Only reconcile two mounted activity projections.
    if(!activity()||next.run.id!==previous?.run?.id||next.projection!==previous.projection||!previous.messages_page||!next.messages_page)return next;
    // The first live tail (and any SSE refresh before the around GET lands)
    // is not the saved reader. Keep the bookmark until the restore commits.
    if(state.messageCursor&&!previous.historyWindow)return next;
    const el=pane(),reading=previous.historyWindow||el&&!captureScroll(el).follow;
    if(!reading){next.historyWindow=false;clearBookmark();return next}
    next.messages=previous.messages;next.historyWindow=true;
    const total=Math.max(previous.messages_page.total,next.messages_page.total);
    next.messages_page={...previous.messages_page,total,has_more_after:previous.messages_page.end<total};
    Object.assign(next,mergeRecords(previous,next,next.messages,true));
    remember(next);return next;
  }
  function load(query={},position='preserve'){
    const id=state.selected,key=id+':'+JSON.stringify(query);
    if(pending?.key===key)return pending.promise;
    cancel();const token=epoch,abort=controller=new AbortController();
    const direction=query.before?'before':query.after?'after':Object.keys(query).length?'around':'latest';
    state.messagesLoading=true;render();
    const params=new URLSearchParams({limit:String(PAGE_SIZE),...query});
    const promise=(async()=>{try{
      let page,current;
      // A committed message can overtake this GET. Re-read that known dirty
      // latest page instead of rolling the accepted ledger count backwards.
      for(let attempt=0;;attempt++){
        page=await api(`/runs/${encodeURIComponent(id)}/messages?${params}`,'GET',undefined,{signal:abort.signal});
        if(abort.signal.aborted||token!==epoch||id!==state.selected||!state.historyDetail||!activity())return false;
        current=state.snap;if(current?.run.id!==id)return false;
        if(direction!=='latest'||page.messages_page.total>=(current.messages_page?.total||0))break;
        if(attempt){state.messagesError='消息仍在更新，请重试加载最新历史';state.messageRetry={query,position};state.messagesLoading=false;render();return false}
      }
      // The reader may move while the request is in flight; capture at commit.
      const saved=position==='restore'&&state.messageAnchor?state.messageAnchor:anchor();
      const merged=direction==='before'||direction==='after'?mergeMessages(current,page,direction,saved,pane()):{messages:page.messages,messages_page:page.messages_page};
      const total=Math.max(merged.messages_page.total,current.messages_page?.total||0);
      merged.messages_page={...merged.messages_page,total,has_more_after:merged.messages_page.end<total};
      const records=mergeRecords(current,page,merged.messages);
      Object.assign(current,merged,records);
      current.historyWindow=direction!=='latest';
      if(!current.historyWindow)clearBookmark();
      state.messagesLoading=false;render();
      const el=pane();
      if(el){
        if(position==='start')restoreScroll(el,{...saved,top:0,id:undefined,tool:undefined,follow:false});
        else restoreScroll(el,saved,{follow:direction==='latest'&&position==='end'});
        // The old group key may have left the bounded window. Save what is
        // actually visible after reconciliation and scroll compensation.
        remember(current);
      }
      return true;
    }catch(error){
      if(!abort.signal.aborted&&token===epoch&&id===state.selected){if(error.status===404&&(query.request||query.call)){state.messagesLoading=false;render();throw error}state.messagesError=error.message;state.messageRetry={query,position};state.messagesLoading=false;render();throw error}
      return false;
    }finally{if(token===epoch){pending=null;controller=null;state.messagesLoading=false}}})();
    pending={key,promise};return promise;
  }
  function onScroll(direction){
    const el=pane(),current=state.snap,page=current?.messages_page;
    if(!el||!page||pending||state.messagesError||!state.historyDetail||!activity())return Promise.resolve(false);
    const nearTop=atEdge(el,'before'),nearBottom=atEdge(el,'after');
    if(direction<0&&nearTop&&page.has_more_before)return load({before:page.oldest});
    if(direction>0&&nearBottom&&page.has_more_after)return load({after:page.newest});
    if(direction>0&&nearBottom&&current.historyWindow){current.historyWindow=false;clearBookmark();render();const el=pane();if(el)restoreScroll(el,anchor(),{follow:true});return Promise.resolve(true)}
    return Promise.resolve(false);
  }
  function latest(){
    if(pending||state.snap?.historyWindow||state.snap?.messages_page?.has_more_after)return load({},'end');
    cancel();if(state.snap)state.snap.historyWindow=false;clearBookmark();render();
    const el=pane();if(el)restoreScroll(el,anchor(),{follow:true});return Promise.resolve(true);
  }
  function bind(){
    const el=pane();if(!el||el===boundPane)return;boundPane=el;
    readerDirection(el);
    const advance=direction=>{if(direction){remember();onScroll(direction).catch(()=>{})}};
    el.addEventListener('scroll',()=>advance(readerDirection(el)),{passive:true});
    // At an edge a short page has no native movement to observe.
    el.addEventListener('wheel',event=>{if(event.ctrlKey||event.target.closest('[data-scroll]')!==el)return;const direction=Math.sign(event.deltaY);if(direction<0&&el.scrollTop<=0||direction>0&&el.scrollHeight-el.clientHeight-el.scrollTop<=0)advance(direction)},{passive:true});
    let touchY;
    el.addEventListener('touchstart',event=>{touchY=event.touches.length===1?event.touches[0].clientY:undefined},{passive:true});
    el.addEventListener('touchmove',event=>{
      if(touchY===undefined||event.touches.length!==1||event.target.closest('[data-scroll]')!==el)return;
      const y=event.touches[0].clientY,direction=Math.sign(touchY-y);touchY=y;
      if(el.scrollHeight<=el.clientHeight)advance(direction);
    },{passive:true});
    for(const name of ['touchend','touchcancel'])el.addEventListener(name,()=>{touchY=undefined},{passive:true});
    el.addEventListener('keydown',event=>{if(event.target!==el)return;const direction=['ArrowUp','PageUp','Home'].includes(event.key)?-1:['ArrowDown','PageDown','End'].includes(event.key)?1:0;advance(direction)});
  }
  return {cancel,refresh,load,onScroll,latest,bind,remember};
}
