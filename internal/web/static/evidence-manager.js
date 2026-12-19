import {esc,btn,empty,short} from './ui.js';
import {evidenceCard,evidenceReading,evidenceDetail,sourceLabel} from './evidence.js';
import {evidencePresentation} from './evidence-report.js';
import {chainPanel} from './evidence-chains.js';

// Muteki EvidenceChain.tsx (144df766): summary-first reading. ARTEX tasks and
// findings (e6ec569): scoped deletion choices and cross-task management.
// ARTEX dd57f6b: files-tab mode switch and llm-records list/detail. Run and
// catalog views share presentation, never their sources or selected identities.
const context=entry=>({catalogRun:entry.run_id,reportLinks:entry.report_links||[],run:{id:entry.run_id},actions:entry.action?[entry.action]:[]});
export const evidenceKey=entry=>entry.run_id+'/'+entry.evidence.id;

// The empty select value means all; `missing` is an explicit source verdict.
const unsetStatus='__unset__';
function recordRows(s,runID=''){
  const query=((runID?s.evidenceQuery:s.catalogQuery)||'').trim().toLowerCase();
  const status=runID?s.evidenceStatus:s.catalogStatus;
  const relation=(runID?s.evidenceRelation:s.catalogRelation)||'report';
  const records=runID?s.snap.evidence||[]:s.catalog||[];
  const rows=[],states=new Set(['verified','unverified','invalid']);
  let cited=0;
  for(const record of records){
    const e=runID?record:record.evidence,snap=runID?s.snap:context(record);
    const p=evidencePresentation(e,snap);
    if(p.reportRelated)cited++;
    states.add(e.verification||'');
    if(!runID&&s.catalogRun&&record.run_id!==s.catalogRun)continue;
    if(!runID&&s.catalogSource&&!!record.run_deleted!==(s.catalogSource==='retained'))continue;
    if(relation!=='all'&&(relation==='report')!==p.reportRelated)continue;
    if(status&&(e.verification||unsetStatus)!==status)continue;
    if(query){
      const action=runID?p.action:record.action;
      const fields=[snap.run.id,runID?s.snap.run.goal:record.run_goal,e.id,e.type,e.content_hash,e.request_id,e.call_id,
        e.source_event_sequence>0?'#'+e.source_event_sequence:'',e.verification,sourceLabel(e.verification),
        action?.name,action?.local_name,action?.remote_name,action?.server_name,p.title,p.summary,e.content];
      if(!fields.some(field=>String(field??'').toLowerCase().includes(query))&&
         !JSON.stringify(runID?[e,p]:p.links).toLowerCase().includes(query)&&
         !evidenceReading(e).summary.toLowerCase().includes(query))continue;
    }
    rows.push({record,e,snap,p});
  }
  return {rows,total:records.length,cited,states,relation,status};
}
export const catalogVisible=s=>recordRows(s).rows.map(({record})=>record);

function catalogFilters(s){
  const runs=new Map(s.catalog.map(entry=>[entry.run_id,entry]));
  return `<label>来源会话<select id="catalog-run" data-ephemeral="true">
    <option value="">全部会话 · ${runs.size}</option>
    ${s.catalogRun&&!runs.has(s.catalogRun)?`<option selected value="${esc(s.catalogRun)}">${esc(s.catalogRun)} · 已无记录</option>`:''}
    ${[...runs.values()].map(entry=>`<option value="${esc(entry.run_id)}" ${s.catalogRun===entry.run_id?'selected':''}>${esc(short(entry.run_id))} · ${esc(entry.run_goal.slice(0,60))}${entry.run_deleted?'（已隐藏，证据保留）':''}</option>`).join('')}
  </select></label>
  <label>会话归属<select id="catalog-source" data-ephemeral="true"><option value="">全部来源</option><option value="current" ${s.catalogSource==='current'?'selected':''}>现有会话</option><option value="retained" ${s.catalogSource==='retained'?'selected':''}>隐藏后保留</option></select></label>`;
}
function recordsPanel(s,runID){
  const error=!runID&&s.catalogError?`<p class="inline-error" role="alert">${esc(s.catalogError)}${s.catalog?' · 下方为上次读取的记录':''}</p>`:'';
  if(!runID&&!s.catalog)return error||'<p role="status" class="note">正在读取原始操作记录…</p>';
  if(runID&&s.snap.projection==='activity')return '<p role="status" class="note">正在读取当前任务的证据…</p>';
  const {rows,total,cited,states,relation,status}=recordRows(s,runID);
  const prefix=runID?'evidence':'catalog',query=runID?s.evidenceQuery:s.catalogQuery;
  const ranges=[['report','报告引用',cited],['unlinked','未引用',total-cited],['all','全部记录',total]];
  if(status)states.add(status===unsetStatus?'':status);
  const filters=`<div class="catalog-filters">
    <label>搜索证据<input id="${prefix}-query" data-ephemeral="true" type="search" value="${esc(query)}" placeholder="证据、工具、请求、#事件或哈希"></label>
    <label>记录范围<select id="${prefix}-relation" data-ephemeral="true">${ranges.map(([key,name,count])=>`<option value="${key}" ${relation===key?'selected':''}>${name} · ${count}</option>`).join('')}</select></label>
    <label>来源校验<select id="${prefix}-status" data-ephemeral="true"><option value="">全部状态</option>${[...states].map(value=>`<option value="${esc(value||unsetStatus)}" ${status===(value||unsetStatus)?'selected':''}>${esc(sourceLabel(value))}</option>`).join('')}</select></label>
    ${runID?'':catalogFilters(s)}
  </div>`;
  let selection='',actions='',count=`匹配 ${rows.length} / ${total} 条`;
  const selected=new Set(runID?[]:s.catalogSelected);
  if(!runID){
    const selectedCount=s.catalog.filter(entry=>selected.has(evidenceKey(entry))).length;
    const visibleSelected=rows.filter(({record})=>selected.has(evidenceKey(record))).length;
    selection=`<label class="checkbox-label"><input id="catalog-all" data-ephemeral="true" type="checkbox" ${rows.length&&visibleSelected===rows.length?'checked':''} ${rows.length?'':'disabled'}>选择当前 ${rows.length} 条</label>`;
    count+=` · 已选 ${selectedCount} 条${selectedCount>visibleSelected?`（其中 ${selectedCount-visibleSelected} 条不在当前筛选中）`:''}`;
    actions=btn('catalog-delete-selected','删除所选',selectedCount?'':'disabled');
  }
  const list=rows.map(({record,e,snap,p})=>{
    if(runID)return evidenceCard(e,snap,p);
    const key=evidenceKey(record);
    return evidenceCard(e,snap,p,{entry:record,key,selected:selected.has(key)});
  }).join('');
  const hint=relation==='report'&&cited<total?`另有 ${total-cited} 条未被报告引用。将「记录范围」切到「全部记录」查看。`:'请调整搜索或筛选条件。';
  return `${error}${filters}<div class="catalog-actions">${selection}<span role="status">${count}</span>${actions}</div>
    <div class="catalog-list ${runID?'task-records':'global-records'}">${list?`<div class="catalog-columns" aria-hidden="true"><span>证据 / 摘要</span><span>工具与来源</span><span>来源校验 / 报告引用</span><span>操作</span></div>${list}`:empty(total?'没有匹配证据':'尚无证据',total?hint:'有原始操作记录后，可在这里查阅来源和报告引用。')}</div>`;
}

export function evidenceManager(s,runID=''){
  const records=s.catalogMode==='records';
  const modes=[['chains','操作证据链','#evidence'],['records','原始操作记录','#evidence/records']];
  const toggle=modes.map(([mode,text,href])=>{
    const active=records===(mode==='records');
    const count=mode==='records'&&runID&&s.snap.projection!=='activity'?`<span>${(s.snap.evidence||[]).length}</span>`:'';
    return runID?btn('catalog-mode',text+count,`data-mode="${mode}" aria-pressed="${active}"`):`<a href="${href}" aria-current="${active?'page':'false'}">${text}</a>`;
  }).join('');
  return `<section id="record-panel-evidence" class="evidence-desk" aria-label="${runID?'当前任务':'全部任务'}的证据与来源">
    <div class="catalog-head">
      <div class="catalog-modes" role="group" aria-label="证据视图">${toggle}</div>
      <div class="catalog-scope">${runID?`当前任务 · <code title="${esc(runID)}">${esc(short(runID))}</code> <a href="${records?'#evidence/records':'#evidence'}">查看全部任务 ↗</a>`:'全部任务 · 含已隐藏会话保留的证据'}</div>
      <div class="buttons">${btn('chain-compose','整理证据链')}${runID?btn('export','证据 JSON ↓','data-format="evidence"'):''}${records?(runID?'':btn('catalog-refresh','刷新')):btn('chain-refresh','刷新链路')}</div>
    </div>
    <div id="evidence-records" tabindex="-1">${records?recordsPanel(s,runID):chainPanel(s,runID)}</div>
  </section>`;
}
export function catalogDetail(entry){
  const source=entry.run_deleted?'会话已隐藏，证据保留':btn('catalog-open-run','打开来源会话',`data-id="${esc(entry.run_id)}"`);
  return `<div class="buttons catalog-detail-head">${btn('dialog-cancel','← 返回记录')}${source}</div>
    <details class="catalog-goal"><summary>来源会话 · ${esc(entry.run_goal.slice(0,60))}</summary><p>${esc(entry.run_goal)}</p></details>
    ${evidenceDetail(entry.evidence,context(entry))}
    <div class="buttons section-gap">${btn('catalog-delete','删除此证据',`data-run="${esc(entry.run_id)}" data-id="${esc(entry.evidence.id)}"`)}</div>`;
}
globalThis.document?.addEventListener('change',({target})=>{
  if(target.id!=='run-delete-mode'||target.form?.id!=='run-delete-form')return;
  const files=target.form.querySelector('#run-delete-files');
  files.disabled=target.value!=='permanent';
  if(files.disabled)files.checked=false;
});
export function runDeleteForm(run,count){
  return `<form id="run-delete-form" data-run="${esc(run.id)}" class="field-stack"><p class="delete-target">${esc(run.goal)}</p><label>处理方式<select id="run-delete-mode"><option value="permanent">永久删除会话及其 Worker 子运行</option>${run.deleted?'':'<option value="hide">仅隐藏，保留全部历史和证据</option>'}</select></label><label class="checkbox-label"><input id="run-delete-files" type="checkbox"> 删除独占工作目录（含任务专用临时目录），包括 Worker；仅永久删除时生效</label><p class="note">永久删除会清除对话、思考、请求响应、事件、证据链和子运行记录，并清理未共享的执行产物，操作后不可恢复。其他任务仍引用这些记录时会列出来源并停止删除。默认保留独占工作目录。勾选后仅删除各 Run 的独占工作目录及其中的任务专用临时目录。共享上传、原始输入、旧公共目录和目录外文件（含系统 /tmp 中的文件）均不在自动删除范围。仅隐藏不清除数据。</p><div class="buttons">${btn('dialog-cancel','取消')}<button type="submit" class="danger">确认所选操作</button></div></form>`;
}
export function evidenceDeleteForm(entries){
  return `<form id="catalog-delete-form" class="field-stack" data-keys="${esc(JSON.stringify(entries.map(evidenceKey)))}"><p>删除所选 ${entries.length} 条证据？</p><p class="note">删除证据原始记录及独占产物；共享产物和历史叙述保留。有关联引用或仍在运行的记录会保留并显示原因。</p><ul class="delete-target">${entries.slice(0,8).map(entry=>`<li>${esc(entry.evidence.id)} · ${esc(entry.run_goal.slice(0,100))}</li>`).join('')}${entries.length>8?`<li>另 ${entries.length-8} 条</li>`:''}</ul><div class="buttons">${btn('dialog-cancel','取消')}<button type="submit" class="danger" ${entries.length?'':'disabled'}>确认删除证据</button></div></form>`;
}
