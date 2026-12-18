import {btn,esc,json,when} from './ui.js';
import {eventLabel} from './event-labels.js';
import {runLink} from './run-management.js';

// Hints keep their full expected identity. A later hint never relabels an
// earlier one; only the source Run's immutable header can confirm a Worker.
export function timelineSources(s){
  const {run,workers,child_reports,plan}=s.snap,children=new Map();
  const add=(id,task,parent=run.id)=>{
    if(!id||id===run.id)return;
    if(!children.has(id))children.set(id,new Set());
    children.get(id).add(JSON.stringify([parent||'',task||'']));
  };
  for(const r of s.runs||[])if(r.parent_run_id===run.id&&r.parent_task_id)add(r.id,r.parent_task_id);
  for(const t of plan?.tasks||[])add(t.child_run_id,t.id);
  for(const r of child_reports||[])add(r.source_run_id,r.task_id,r.parent_run_id||'');
  for(const w of workers||[])add(w.run_id,w.task_id);
  return [{id:run.id,label:run.parent_task_id?'当前 Worker':'当前 Run'},...Array.from(children,([id,identities])=>{
    const hints=Array.from(identities,identity=>JSON.parse(identity));
    const [parent,task]=hints[0];
    const error=hints.length>1?'来源身份提示冲突：'+hints.map(([p,t])=>(p||'父 Run 缺失')+' / '+(t||'任务缺失')).join('；'):!parent||!task?'来源父 Run 或任务身份缺失':parent!==run.id?'来源父 Run 提示失配':'';
    return {id,label:error?'待核实来源':'Worker · '+task,parent,task,error};
  })];
}

export function receiptActionButton(parent,receipt,ref){
  const locator=esc(ref.request_id||'请求未记录')+' / '+esc(ref.call_id||'调用未记录');
  if(!parent||receipt.parent_run_id!==parent||!receipt.task_id||!receipt.source_run_id||!ref.request_id||!ref.call_id||!['available','historical','changed'].includes(receipt.source_status))return '<span class="note">历史 Action 定位符 <code>'+locator+'</code> · 来源未核实或不可用</span>';
  return btn('recorded-action',locator,`data-run="${esc(receipt.source_run_id)}" data-request="${esc(ref.request_id)}" data-call="${esc(ref.call_id)}" data-parent-run="${esc(receipt.parent_run_id)}" data-parent-task="${esc(receipt.task_id)}"`);
}

export function eventActionButton(run,event){
  const d=event.data||{};
  if(!d.call_id||!(event.type==='action_started'&&d.request_id||event.type==='tool_result'&&d.evidence_id))return '';
  return btn('recorded-action','原始 Action / CAS',`data-run="${esc(run)}" data-event="${esc(event.sequence)}" data-visit="${esc(d.visit)}" data-call="${esc(d.call_id)}" data-request="${esc(d.request_id||'')}"`);
}

export async function readTimeline(sources,api,signal){
  const pages=[];
  for(const source of sources.slice(0,32)){
    signal.throwIfAborted();
    try{
      if(source.error)throw new Error(source.error);
      const params=new URLSearchParams({view:'timeline',limit:'25'});
      if(source.parent){
        if(!source.task)throw new Error('来源任务身份缺失');
        params.set('parent_run_id',source.parent);params.set('parent_task_id',source.task);
      }
      const page=await api('/runs/'+encodeURIComponent(source.id)+'/events/history?'+params,'GET',undefined,{signal});
      if(page.run_id!==source.id||source.parent&&(source.parent!==page.parent_run_id||source.task!==page.parent_task_id))throw new Error('来源父 Run 或任务身份失配');
      pages.push({source,page});
    }catch(error){signal.throwIfAborted();pages.push({source,error:error.message})}
  }
  return pages;
}

export function timelinePanel(s){
  const sources=timelineSources(s),parent=s.snap.run.parent_task_id&&s.snap.run.parent_run_id;
  const link=(id,label)=>`<a href="${esc(runLink(id,{tab:'events'}))}">${esc(label)} · ${esc(id)}</a>`;
  const joint=s.jointHistory?.run===s.snap.run.id?s.jointHistory:null;
  const currentSources=new Map(sources.map(source=>[source.id,source]));
  const pages=(joint?.pages||[]).map(row=>{
    const current=currentSources.get(row.source.id);
    if(!current||current.error||current.parent!==row.source.parent||current.task!==row.source.task)return {source:current||row.source,error:current?.error||'来源身份提示已变化，请重新读取'};
    return row;
  });
  const confirmed=new Set(pages.filter(row=>row.page&&!row.error).map(row=>row.source.id));
  const rows=pages.flatMap(({source,page})=>(page?.events||[]).map(event=>({source,event})));
  // Go writes UTC RFC3339Nano; compare the sub-millisecond remainder before
  // the stable Run/sequence tie-breaker. Sequence alone is local to a Run.
  const stamp=e=>e.created_at&&!e.created_at.startsWith('0001')?Date.parse(e.created_at):Infinity;
  const fraction=e=>(e.created_at?.match(/\.(\d+)/)?.[1]||'').padEnd(9,'0');
  rows.sort((a,b)=>stamp(a.event)-stamp(b.event)||fraction(a.event).localeCompare(fraction(b.event))||a.source.id.localeCompare(b.source.id)||a.event.sequence-b.event.sequence);
  const id=esc(s.snap.run.id),children=sources.slice(1);
  const unconfirmed=children.filter(r=>!confirmed.has(r.id));
  // Report each local identity diagnostic once, without the full list of IDs.
  const issues=[...new Set(unconfirmed.filter(r=>r.error).map(r=>r.error.split('：',1)[0]))];
  const failed=pages.filter(row=>row.error).length;
  if(failed)issues.push(`${failed} 个来源未读取`);
  return `<section class="timeline-sources" aria-label="日志来源">
    <div class="timeline-head"><p>当前单 Run 日志：<code>${id}</code></p>
      ${btn('joint-history',joint?.loading?'正在读取…':'读取联合时间线',joint?.loading?'disabled':'')}
    </div>
    <details class="timeline-source-details" id="timeline-sources-${id}">
      <summary><span>联合来源 ${sources.length}（含当前）</span>${unconfirmed.length?`<span class="source-warning">未核实 ${unconfirmed.length}</span>`:''}${issues.map(text=>`<span class="source-warning">${esc(text)}</span>`).join('')}</summary>
      <nav class="buttons" aria-label="切换原始日志">${parent?link(parent,'父 Run'):''}${children.map(r=>confirmed.has(r.id)?link(r.id,r.label):`<span class="note">${esc(r.label)} · ${esc(r.id)} · ${esc(r.error||'父 Run / 任务尚未核实')}</span>`).join(' ')}</nav>
      <p class="note">联合视图按需合并当前 Run 与已知直属 Worker 的近期摘要；不含分叉会话或孙级。每个来源最近 500 帧内最多 25 条，每次最多 32 个来源。单 Run 日志可分页查原始帧。</p>
      ${pages.map(({source,page,error})=>`<p class="note">${esc(source.label)} ${esc(source.id)}：${error?'未读取 · '+esc(error):`序号 (${esc(page.after)}, ${esc(page.through)}] · ${page.events.length} 条${page.has_more?' · 非完整历史':''}`}</p>`).join('')}
    </details>
    ${pages.length?`<details id="joint-timeline-${id}" open><summary>联合时间线 · ${pages.length} / ${joint.total} 个来源已尝试 · ${rows.length} 条摘要</summary>${rows.map(({source,event:e})=>`<article class="subsection"><time>${stamp(e)===Infinity?'时间未记录':esc(when(e.created_at))}</time> · ${esc(source.label)} · <a href="${esc(runLink(source.id,{tab:'events',event:e.sequence}))}">${esc(source.id)} #${esc(e.sequence)} 原始事件</a><p>${esc(eventLabel(e.type))} · ${esc(e.summary)}</p><code>${esc(Object.entries(e.data||{}).map(([k,v])=>k+'='+v).join(' · '))}</code> ${eventActionButton(source.id,e)}</article>`).join('')}</details>`:''}</section>`;
}

export function recordedActionDetail(run,sequence,action,visit){
  const artifacts=action.result?.artifacts||[];
  return `<p>来源 Run <code>${esc(run)}</code>${sequence?' · 事件 #'+esc(sequence):''} · visit ${esc(visit??'')||'未记录'} · 请求 <code>${esc(action.request_id)}</code> · 调用 <code>${esc(action.call_id)}</code></p><p>当前 Store 中保存的原始 Action；执行状态不代表外部接受。</p>${artifacts.map(ref=>/^[a-f0-9]{64}$/.test(ref.hash)?`<p>${btn('artifact','分段读取 '+esc(ref.kind||'CAS'),`data-hash="${esc(ref.hash)}"`)} <code>${esc(ref.hash)}</code></p>`:'').join('')}<pre>${json(action)}</pre>`;
}
