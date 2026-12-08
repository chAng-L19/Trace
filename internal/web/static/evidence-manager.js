import {esc,label,btn,empty,when,short} from './ui.js';
import {evidenceReading,evidenceDetail} from './evidence.js';
import {evidencePresentation} from './evidence-report.js';
import {chainPanel} from './evidence-chains.js';
const context=entry=>({catalogRun:entry.run_id,reportLinks:entry.report_links||[],run:{id:entry.run_id},actions:entry.action?[entry.action]:[]});
const presentation=entry=>evidencePresentation(entry.evidence,context(entry));

// Muteki EvidenceChain.tsx (144df766) informs summary-first evidence reading;
// ARTEX tasks/page.tsx and findings/page.tsx (e6ec569) inform scoped deletion
// choices and a cross-task management list. Native Trace records stay authoritative.
export const evidenceKey=entry=>entry.run_id+'/'+entry.evidence.id;
function catalogRows(s){
  const query=(s.catalogQuery||'').trim().toLowerCase();
  return (s.catalog||[]).map(entry=>({entry,p:presentation(entry)})).filter(({entry,p})=>((s.catalogRelation||'report')==='all'||((s.catalogRelation||'report')==='report')===p.reportRelated)&&(!s.catalogRun||entry.run_id===s.catalogRun)&&(!s.catalogSource||(s.catalogSource==='retained'?entry.run_deleted:!entry.run_deleted))&&(!s.catalogStatus||entry.evidence.verification===s.catalogStatus)&&(!query||[p.title,p.summary,entry.run_goal,entry.run_id,entry.evidence.id,entry.action?.name,entry.action?.local_name,entry.action?.remote_name,entry.action?.server_name,evidenceReading(entry.evidence).summary,entry.evidence.content].join(' ').toLowerCase().includes(query)));
}
export const catalogVisible=s=>catalogRows(s).map(({entry})=>entry);
export function evidenceManager(s){
	if(s.catalogMode!=='records')return chainPanel(s);
  if(!s.catalog)return `<div class="toolbar"><p class="note">${s.catalogError?esc(s.catalogError):'正在读取关联证据…'}</p>${btn('catalog-refresh','重新读取')}</div>`;
  const rows=catalogRows(s),visible=rows.map(({entry})=>entry),selected=new Set(s.catalogSelected||[]),runs=[...new Map(s.catalog.map(entry=>[entry.run_id,entry])).values()],selectedCount=s.catalog.filter(entry=>selected.has(evidenceKey(entry))).length,visibleSelected=visible.filter(entry=>selected.has(evidenceKey(entry))).length;
  return `<div class="toolbar">${btn('catalog-mode','← 操作证据链','data-mode="chains"')}${btn('chain-compose','将所选操作整理为证据链')}</div><div class="section-label">原始操作记录 <span>${s.catalog.length} 条记录 · ${runs.length} 个来源会话</span></div><p class="note">这些是链路内部的原始操作，默认只筛选报告引用；可切换全部记录后选择整理。</p>${s.catalogError?`<p class="inline-error">${esc(s.catalogError)}</p>`:''}<div class="toolbar catalog-filters"><label>记录范围<select id="catalog-relation" data-ephemeral="true">${[["report","报告引用"],["unlinked","未关联执行记录"],["all","全部记录"]].map(([key,text])=>`<option value="${key}" ${(s.catalogRelation||"report")===key?"selected":""}>${text}</option>`).join("")}</select></label><label>搜索证据<input id="catalog-query" data-ephemeral="true" type="search" value="${esc(s.catalogQuery||'')}" placeholder="内容、工具、会话或证据 ID…"></label><label>来源会话<select id="catalog-run" data-ephemeral="true"><option value="">全部会话</option>${runs.map(entry=>`<option value="${esc(entry.run_id)}" ${s.catalogRun===entry.run_id?'selected':''}>${esc(entry.run_goal.slice(0,60))}${entry.run_deleted?'（已隐藏，证据保留）':''}</option>`).join('')}</select></label><label>会话归属<select id="catalog-source" data-ephemeral="true"><option value="">全部来源</option><option value="current" ${s.catalogSource==='current'?'selected':''}>现有会话</option><option value="retained" ${s.catalogSource==='retained'?'selected':''}>隐藏会话后保留</option></select></label><label>来源校验<select id="catalog-status" data-ephemeral="true"><option value="">全部状态</option>${[['verified','来源完整'],['unverified','来源未验证'],['invalid','来源失效']].map(([key,text])=>`<option value="${key}" ${s.catalogStatus===key?'selected':''}>${text}</option>`).join('')}</select></label></div><div class="toolbar catalog-actions"><label class="checkbox-label"><input id="catalog-all" data-ephemeral="true" type="checkbox" ${visible.length&&visible.every(entry=>selected.has(evidenceKey(entry)))?'checked':''} ${visible.length?'':'disabled'}>选择当前 ${visible.length} 条</label><span class="note" role="status">匹配 ${visible.length} / ${s.catalog.length} 条 · 已选 ${selectedCount} 条${selectedCount>visibleSelected?`（其中 ${selectedCount-visibleSelected} 条不在当前筛选中）`:''}</span><div class="buttons">${btn('catalog-refresh','刷新')}${btn('catalog-delete-selected','删除所选',selectedCount?'':'disabled')}</div></div><div class="catalog-list">${rows.map(({entry,p})=>{
    const e=entry.evidence,key=evidenceKey(entry),reading=evidenceReading(e);
    return `<article class="catalog-row"><label class="catalog-select"><input type="checkbox" data-catalog-key="${esc(key)}" aria-label="选择证据 ${esc(e.id)}，来源 ${esc(entry.run_goal)}" ${selected.has(key)?'checked':''}></label><button type="button" class="catalog-title" data-action="catalog-detail" data-run="${esc(entry.run_id)}" data-id="${esc(e.id)}"><h3>${esc(p.title)}</h3><p>${esc(p.summary)}</p><small>${esc(short(e.id))} · ${when(entry.created_at||e.created_at)} · ${esc(entry.run_goal.slice(0,100))}${entry.run_deleted?' · 会话已隐藏，证据保留':''}</small></button><div class="catalog-row-actions"><span class="status ${esc(e.verification)}">${esc(reading.source)}</span>${btn('catalog-detail','详情',`data-run="${esc(entry.run_id)}" data-id="${esc(e.id)}"`)}${btn('catalog-delete','删除',`data-run="${esc(entry.run_id)}" data-id="${esc(e.id)}"`)}</div></article>`;
  }).join('')||empty(s.catalog.length?'没有匹配证据':'暂无关联证据',s.catalog.length?'调整搜索或筛选条件后重试。':'执行工具后可在此集中查看；选择“仅隐藏”可保留证据；永久删除会清除原始记录。')}</div>`;
}
export function catalogDetail(entry){
  const back='<div class="buttons">'+btn('dialog-cancel','← 返回关联证据')+'</div>';
  const source='<details class="request-details section-gap"><summary>来源会话 · '+esc(entry.run_goal.slice(0,60))+(entry.run_deleted?' · 会话已隐藏，证据保留':'')+'</summary><p>'+esc(entry.run_goal)+'</p><div class="buttons">'+(entry.run_deleted?'':btn('catalog-open-run','打开来源会话','data-id="'+esc(entry.run_id)+'"'))+'</div></details><div class="buttons section-gap">'+btn('catalog-delete','删除此证据','data-run="'+esc(entry.run_id)+'" data-id="'+esc(entry.evidence.id)+'"')+'</div>';
  return back+evidenceDetail(entry.evidence,context(entry))+source;
}
globalThis.document?.addEventListener('change',({target})=>{
  if(target.id!=='run-delete-mode'||target.form?.id!=='run-delete-form')return;
  const files=target.form.querySelector('#run-delete-files');
  files.disabled=target.value!=='permanent';
  if(files.disabled)files.checked=false;
});
export function runDeleteForm(run,count){
  return `<form id="run-delete-form" data-run="${esc(run.id)}" class="field-stack"><p class="delete-target">${esc(run.goal)}</p><label>处理方式<select id="run-delete-mode"><option value="permanent">永久删除会话及其 Worker 子运行</option>${run.deleted?'':'<option value="hide">仅隐藏，保留全部历史和证据</option>'}</select></label><label class="checkbox-label"><input id="run-delete-files" type="checkbox"> 清除该任务生成的文件（仅永久删除时生效，包含 Worker 的独占工作目录）</label><p class="note">永久删除会清除对话、思考、请求响应、事件、证据链和子运行记录，并清理未共享的执行产物，操作后不可恢复。其他任务仍引用这些记录时会列出来源并停止删除。默认保留独占工作目录。共享上传、原始输入、旧公共目录和目录外文件均保留。仅隐藏不清除数据。</p><div class="buttons">${btn('dialog-cancel','取消')}<button type="submit" class="danger">确认所选操作</button></div></form>`;
}
export function evidenceDeleteForm(entries){
  return `<form id="catalog-delete-form" class="field-stack" data-keys="${esc(JSON.stringify(entries.map(evidenceKey)))}"><p>删除所选 ${entries.length} 条证据？</p><p class="note">删除证据原始记录及独占产物；共享产物和历史叙述保留。有关联引用或仍在运行的记录会保留并显示原因。</p><ul class="delete-target">${entries.slice(0,8).map(entry=>`<li>${esc(entry.evidence.id)} · ${esc(entry.run_goal.slice(0,100))}</li>`).join('')}${entries.length>8?`<li>另 ${entries.length-8} 条</li>`:''}</ul><div class="buttons">${btn('dialog-cancel','取消')}<button type="submit" class="danger" ${entries.length?'':'disabled'}>确认删除证据</button></div></form>`;
}
