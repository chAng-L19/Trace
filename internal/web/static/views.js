import {localToolGroups} from './local-tools.js';
import {reportDownloads} from './delivery.js';
import {runWorkspace,workspaceDialogueHead,eventHistory,artifactRows,artifactsPanel,finalReportStatus} from './workspace.js';
import {workerPanel} from './workers.js';
import {evidenceCard} from './evidence.js';
import {chainPanel} from './evidence-chains.js';
import {evidencePresentation} from './evidence-report.js';
import {evidenceManager} from './evidence-manager.js';
import {requirementsEditor} from './verification.js';
import {creationOptions,archiveSearch,parseRunRoute} from './run-management.js';
import {attachmentPicker} from './attachments.js';
import {settings} from './settings.js';
import {assetGraph,explorationGraph} from './graphs.js';
import {taskForm,resultPanel} from './workforms.js';
import {directRunningWorkers,occupiedWorkerCount,esc,json,status,label,when,short,empty,field,btn,evidenceLinks,pauseReason,runActive} from './ui.js';

export const pageInfo={overview:['任务中枢','01 / OPERATIONS'],history:['运行档案','02 / RUN ARCHIVE'],planner:['计划与协作','03 / PLANNER & WORKERS'],assets:['资产与探索','04 / EXPLORATION MAP'],evidence:['关联证据','05 / EVIDENCE MANAGER'],events:['实时记录','06 / EVENT TELEMETRY'],settings:['能力配置','07 / SYSTEM CONFIGURATION']};
export const settingsRoutes={provider:'models',tools:'mcp',local:'local-tools',skills:'skills'};
export function resolveRoute(hash,selected=''){const route=hash.replace(/^#/,'');if(['planner','assets','events'].includes(route))return selected?{page:'history',historyDetail:true,runID:selected,deepLink:{tab:route}}:{page:'history',historyDetail:false};if(route.startsWith('history/'))return parseRunRoute(route);const tab=Object.keys(settingsRoutes).find(key=>settingsRoutes[key]===route);return tab?{page:'settings',settingTab:tab}:{page:pageInfo[route]?route:'overview',...(route==='settings'?{settingTab:'provider'}:{}),...(route==='history'?{historyDetail:false}:{})}}
// Execution presence and recorded run state are separate. Keep an absent
// execution flag on the normal status path, just as runActive does.
function sessionStatus(r,compact=false){
  if(r.execution_active!==false||!['running','waiting_tool'].includes(r.status))return status(r.status);
  const recorded=esc(label(r.status));
  return `<span class="status dormant" title="记录状态：${recorded}" aria-label="当前未执行，可恢复。记录状态：${recorded}">${compact?'未执行':'当前未执行，可恢复'}</span>`;
}
function runCard(r,mode){
  const title=esc(r.title||r.goal),id=esc(r.id),updated=when(r.updated_at);
  if(r.deleted)return `<article class="session-row">
    <div class="run-card"><span class="session-name">${title}</span><small>已隐藏 · ${updated}</small></div>
    <div class="session-actions">${btn('archive-delete','永久删除',`data-id="${id}"`)}</div>
  </article>`;
  const recent=mode==='recent',active=runActive(r),runnable=!active&&['created','paused','failed','running','waiting_tool'].includes(r.status);
  const start=(r.status==='paused'||(recent&&runnable&&r.status!=='created'))?'恢复':'运行';
  const rename=btn('session-rename','命名',`data-run="${id}"`);
  const archive=btn('session-archive',r.archived?'取消归档':'归档',`data-run="${id}" data-archived="${!!r.archived}"`);
  const run=btn('archive-run',start,`data-id="${id}" aria-label="${start}会话：${esc(r.goal)}" ${runnable?'':'disabled'}`);
  const pause=btn('archive-pause','暂停',`data-id="${id}" aria-label="暂停会话：${esc(r.goal)}" ${active?'':'disabled'}`);
  const remove=btn('archive-delete','删除',`data-id="${id}" aria-label="删除会话：${esc(r.goal)}" ${active?'disabled':''}`);
  const actions=recent?`${run}${pause}
      <details class="session-more" id="recent-actions-${id}"><summary aria-label="更多会话操作：${title}">更多</summary><div class="buttons">${rename}${archive}${remove}</div></details>`:rename+archive+run+pause+remove;
  return `<article class="session-row"${recent?` id="recent-session-${id}"`: ''}>
    <button class="run-card" data-action="select" data-id="${id}">
      <span class="session-name">${title}</span><small>${updated}${r.parent_run_id?' · 分支会话':''}</small>
    </button>
    ${recent?sessionStatus(r,true):status(r.status)}
    <div class="session-actions">${actions}</div>
  </article>`;
}
const stats=items=>`<div class="stats">${items.map(([n,label])=>`<div class="stat"><strong>${esc(n)}</strong><span>${esc(label)}</span></div>`).join('')}</div>`;
function selector(s){if(s.embedded)return '';return `<div class="toolbar ${s.page==='history'?'task-selector':''}"><label>当前运行<select id="run-selector" data-ephemeral="true" aria-label="当前运行">${s.runs.map(r=>`<option value="${esc(r.id)}" ${r.id===s.selected?'selected':''}>${esc(label(r.status))} · ${esc(short(r.id))}${r.parent_run_id?' / 子运行':''} / ${esc(r.goal.slice(0,65))}</option>`).join('')}</select></label><div class="buttons">${btn('snapshot','快照')}${reportDownloads(s.snap)}${btn('export','JSON ↓','data-format="json"')}</div></div>`}
function controls(r,messages){const active=runActive(r);return `<div class="buttons">${r.status==='completed'?btn('continue','补充指令并继续 →'):btn(r.status==='created'?'run':'resume',r.status==='created'?'开始运行 →':'恢复运行 →',r.status==='cancelled'||active?'disabled':'')}${btn('pause','暂停',['running','waiting_tool'].includes(r.status)?'':'disabled')}${btn('cancel','取消运行',['completed','cancelled'].includes(r.status)?'disabled':'')}${btn('branch','创建分支',messages?.length?'':'disabled')}</div>`}
function overview(s){
  const sessions=s.runs.filter(r=>!r.parent_task_id),visible=sessions.filter(r=>!r.archived),workers=s.runs.length-sessions.length;
  const mcpCount=s.config?(s.config.mcp||[]).length+localToolGroups(s.config,s.tools).length:'…';
  const recent=visible.slice(0,8);
  return `<div class="overview-intro">
      <p><span>${visible.length} 个未归档会话</span><span>${sessions.length-visible.length} 个已归档</span><span>另含 ${workers} 个 Worker 子运行</span></p>
      <a href="#history">查看运行档案 →</a>
    </div>
    ${stats([[sessions.length,'会话档案'],[sessions.filter(runActive).length,'正在运行'],[sessions.filter(r=>r.status==='paused').length,'已暂停'],[mcpCount,'MCP 接入']])}
    <div class="overview-grid">
      <form id="new-run-form" class="new-run" aria-labelledby="new-run-heading">
        <h2 class="section-label" id="new-run-heading">新建任务</h2>
        <label for="new-goal">研究目标<textarea id="new-goal" required placeholder="描述研究对象和需要完成的工作…"></textarea></label>
        ${attachmentPicker()}${creationOptions()}${requirementsEditor()}
        <div class="form-row end"><label class="checkbox-label"><input id="start-now" type="checkbox" checked>创建后立即运行</label><button class="primary">创建任务 →</button></div>
      </form>
      <section class="recent">
        <h2 class="section-label">最近运行 <span>显示 ${recent.length} 条</span></h2>
        <div class="run-list">${recent.map(r=>runCard(r,'recent')).join('')||(s.runsLoaded===false?'<p class="note" role="status">正在读取运行档案…</p>':s.listError?`<p class="inline-error">${esc(s.listError)}</p>`:empty('尚未创建任务','填写目标，开始第一条可追溯的运行。'))}</div>
        <p class="note">子运行请进入父会话的计划与协作查看。运行结束与验证结论分别记录。</p>
      </section>
    </div>`;
}
const chainCount=snap=>snap.totals?.evidence_chains??new Set([...(snap.evidence_chains||[]).map(c=>snap.run.id+'/'+c.id+'/'+c.content_hash),...(snap.evidence_chain_refs||[]).map(r=>r.source_run_id+'/'+r.chain_id+'/'+r.chain_hash)]).size;
function taskTabs(s){
  const snap=s.snap,active=s.taskTab||'activity',totals=snap.totals;
  const tasks=totals?.tasks??(snap.plan?.tasks||[]).length;
  const reports=totals?.reports??new Set((snap.reports||[]).map(r=>r.kind+'/'+r.subject_id)).size;
  const files=totals?.artifacts??artifactRows(snap).filter(a=>!a.archive).length;
  const planSummary=`本计划 · ${occupiedWorkerCount(snap)} 占槽 / ${directRunningWorkers(snap)} 直属运行中 / ${totals?.workers??(snap.workers||[]).length} 历史`;
  const tabs=[
    ['activity','运行工作区'],
    ['assets','资产与探索',`${tasks} 方向 / ${totals?.assets??(snap.assets||[]).length} 资产`],
    ['evidence','证据链',chainCount(snap)],
    ['artifacts','报告与文件',reports+files],
    ['result','运行结论'],
    ['planner','计划',tasks,planSummary],
    ['events','原始事件'],
  ];
  return `<nav class="tabs task-tabs" aria-label="当前任务内容">${tabs.map(([key,text,count,detail])=>{
    const attrs=`data-tab="${key}" id="task-tab-${key}" aria-current="${active===key?'page':'false'}"`;
    if(count===undefined)return btn('task-tab',esc(text),attrs);
    const full=esc(`${text} · ${count}${detail?' / '+detail:''}`);
    return btn('task-tab',`${esc(text)}<span class="tab-count">${esc(count)}</span>`,`${attrs} title="${full}" aria-label="${full}"`);
  }).join('')}</nav>`;
}
function history(s){
  const snap=s.snap,r=snap?.run,tab=s.taskTab||'activity';
  if(s.historyDetail&&s.runLoading)return `<div class="session-breadcrumb">${btn('archive-back','← 全部会话')}</div><div class="task-placeholder" aria-hidden="true"><div class="skeleton-line"></div><div class="skeleton-line"></div></div><div class="run-grid task-workbench workspace-loading" aria-busy="true"><div class="workspace-column"><section class="panel workspace-panel">${workspaceDialogueHead()}<div class="conversation"><p class="note" role="status">正在读取会话…</p><div class="skeleton-line"></div><div class="skeleton-line"></div></div></section></div><aside class="task-inspector" aria-label="运行状态"><div class="workspace-secondary"><p class="note" role="status">正在读取运行状态…</p></div></aside></div>`;
  if(s.historyDetail&&s.runError)return `<div class="session-breadcrumb">${btn('archive-back','← 全部会话')}</div><p class="inline-error">${esc(s.runError)}</p>${btn('run-retry','重新读取会话')}`;
  if(!snap||s.historyDetail===false){
    const sessions=(s.historyHidden?(s.hiddenRuns||[]):s.runs).filter(run=>!run.parent_task_id&&(s.historyHidden||!!run.archived===!!s.historyArchived));
    const matches=sessions.filter(run=>(!s.historyStatus||run.status===s.historyStatus)&&((run.title||'')+' '+run.goal+' '+run.id).toLowerCase().includes((s.historyFilter||'').toLowerCase()));
    const archive=`${archiveSearch(s)}<div class="toolbar">${btn('archive-archived',s.historyArchived?'← 未归档会话':'已归档会话',`aria-pressed="${!!s.historyArchived}"`)}${btn('archive-hidden',s.historyHidden?'← 现有会话':'已隐藏会话',`aria-pressed="${!!s.historyHidden}"`)}${s.historyHidden?'<span class="note">隐藏记录仍占用存储，可在此永久删除。</span>':''}</div><details id="run-archive-list" class="archive-list" open><summary>运行档案 <span>会话 ${matches.length} / ${sessions.length}</span></summary><div class="archive-filters"><label>搜索会话<input id="history-filter" data-ephemeral="true" class="history-filter" value="${esc(s.historyFilter||'')}" placeholder="搜索会话标题…"></label><label>运行状态<select id="history-status" data-ephemeral="true"><option value="">全部状态</option>${[...new Set(sessions.map(run=>run.status))].map(value=>`<option value="${value}" ${s.historyStatus===value?'selected':''}>${label(value)}</option>`).join('')}</select></label></div><div class="run-list">${matches.map(r=>runCard(r)).join('')||(s.historyHidden&&s.hiddenRuns===undefined?'<p role="status">正在读取已隐藏会话…</p>':empty('没有匹配的会话',s.historyHidden?'当前没有已隐藏会话。':'创建任务后，会话会显示在这里。'))}</div></details>`;
    return `${s.listError?`<p class="inline-error">${esc(s.listError)}</p>`:s.runsLoaded===false?'<p class="note" role="status">正在读取运行档案…</p>':''}`+archive;
  }
  const title=r.title||r.goal.split('\n')[0];
  const header=`<div class="session-breadcrumb">
      ${btn('archive-back','← 全部会话')}${r.parent_run_id?btn('select','← 父运行',`data-id="${esc(r.parent_run_id)}"`):''}
      <span class="mono">RUN / ${esc(short(r.id))}</span>
      <div class="buttons task-file-actions">
        ${reportDownloads(snap)}
        <details class="task-more" id="task-actions-${esc(r.id)}"><summary>会话操作</summary><div class="buttons">
          ${btn('session-rename','命名')}${btn('session-archive',r.archived?'取消归档':'归档',`data-archived="${!!r.archived}"`)}${btn('copy-link','复制会话链接')}
        </div></details>
      </div>
    </div>
    <header class="run-header task-header">
      <div class="task-control-row">
        <div class="task-title-row"><h1>${esc(title)}</h1>${sessionStatus(r)}</div>
        ${controls(r,snap.messages)}
      </div>
      <div class="task-context">
        <details id="run-goal" class="task-goal"><summary><span class="goal-label">研究目标</span>${r.goal===title?'':`<span class="goal-preview">${esc(r.goal)}</span>`}</summary><pre>${esc(r.goal)}</pre><span class="goal-created">建立 ${when(r.created_at)}</span></details>
        <div class="run-meta"><span class="meta-created">建立 ${when(r.created_at)}</span><span>结果 ${snap.result?status(snap.result.status):'按需读取'}</span></div>
        ${tab==='activity'&&!['completed','cancelled'].includes(r.status)?btn('continue','写指令','aria-controls="message-content"'):''}
      </div>
      ${r.status==='completed'?'<p class="note">本轮已结束，可补充指令继续。验证情况请查看结果状态。</p>':''}${r.error||r.pause_reason?`<p class="inline-error">${esc(r.error||pauseReason(r.pause_reason))}</p>`:''}
    </header>${taskTabs(s)}`;
  const embedded={...s,embedded:true,evidenceTab:tab};
  if(tab!=='activity')return header+`<section class="task-tab-panel" role="region" aria-labelledby="task-tab-${esc(tab)}">${tab==='assets'?assets(embedded):tab==='planner'?planner(embedded):tab==='events'?events(embedded):evidence(embedded)}</section>`;
  return header+runWorkspace(s);
}
export function taskGroups(tasks=[]){return {pending:tasks.filter(t=>['pending','blocked_capability'].includes(t.status)),attention:tasks.filter(t=>['paused','uncertain','failed'].includes(t.status)),history:tasks.filter(t=>!['pending','blocked_capability','running','paused','uncertain','failed'].includes(t.status))}}
function taskCards(p,runID,displayOnly=false){
 const groups=taskGroups(p.tasks);
 const card=t=>{
   const id=esc(t.id),lease=t.lease_until&&!t.lease_until.startsWith('0001')?when(t.lease_until):'';
   const state=displayOnly&&t.status==='verified'?'<span class="status unverified" title="已记录状态；本页未核验来源">已记录 · 待核验</span>':status(t.status);
   return `<article class="planner-card" data-plan-task="${id}">
     <header><span class="mono">${id}</span>${state}</header>
     <p class="plan-goal">${esc(t.goal)}</p>
     <div class="plan-meta">
       <span>${esc(label(t.mode||'explore'))} · 优先级 ${esc(t.priority||0)}</span>
       <span>依赖 ${(t.dependencies||[]).map(esc).join(', ')||'—'}</span>
       ${lease?`<span>租约截止 ${lease}</span>`:''}
       ${t.success_contains?`<details class="plan-predicate" id="plan-predicate-${esc(runID)}-${encodeURIComponent(t.id)}"><summary>执行谓词</summary><pre>${esc(t.success_contains)}</pre></details>`:''}
     </div>
     ${t.error?`<p class="inline-error">${esc(t.error)}</p>`:''}
     <div class="buttons">${btn('task-dispatch','调度 Worker →',`data-task="${id}" ${(p.frontier||[]).includes(t.id)?'':'disabled'}`)}${t.status==='failed'?btn('task-retry','恢复到前沿',`data-task="${id}"`):''}${t.status==='pending'?btn('task-edit','编辑',`data-id="${id}"`):''}${btn('task-detail','详情',`data-id="${id}"`)}${t.child_run_id?btn('select','子运行 ↗',`data-id="${esc(t.child_run_id)}"`):''}</div>
   </article>`;
 };
 return '<section data-task-group="pending">'+(groups.pending.map(card).join('')||empty('暂无待调度任务','等待依赖的任务仍保留在此；运行任务在 Worker 区查看。'))+'</section>'+(groups.attention.length?'<section data-task-group="attention"><h3>待处理任务</h3>'+groups.attention.map(card).join('')+'</section>':'')+(groups.history.length?'<details id="plan-history"><summary>计划历史 · '+groups.history.length+'</summary>'+groups.history.map(card).join('')+'</details>':'');
}
function planner(s){const p=s.snap.plan||{},workers=s.snap.workers||[];return `${selector(s)}${stats([[(p.tasks||[]).length,'计划任务'],[(p.frontier||[]).length,'可开始任务'],[directRunningWorkers(s.snap),'直属运行中 Worker'],[occupiedWorkerCount(s.snap),'本计划有效占槽'],[workers.filter(w=>w.cleanup_status==='completed').length,'完成清理']])}<div class="toolbar plan-toolbar"><p class="note"><span data-worker-tree-capacity>整树 Worker · 读取中</span> · 本计划容量 ${p.capacity??'未记录'} · 就绪工作项（非 Worker 数）：${esc((p.frontier||[]).join(' / ')||'暂无可调度任务')}</p><div class="buttons">${btn('frontier-dispatch','启动可开始任务 →',(p.frontier||[]).length?'':'disabled')}${btn('worker-wait','等待 Worker（30s）',workers.some(w=>w.status==='running')?'':'disabled')}${btn('worker-recover','核对过期 Worker')}</div></div><div class="split"><section><div class="section-label">任务计划 <span>DAG / FRONTIER</span></div>${s.snap.projection==='planner'?'<p class="note">计划显示已记录状态；验证结果请查看证据或结论。</p>':''}${taskCards(p,s.snap.run.id,s.snap.projection==='planner')}<form id="capacity-form" class="form-row section-gap"><label>本计划 Worker 容量<input id="plan-capacity" type="number" min="1" max="32" value="${p.capacity||5}" required></label><button>保存容量</button></form>${taskForm(p.tasks||[],(s.snap.messages||[]).flatMap(m=>m.role==='user'?m.attachments||[]:[]))}<details class="section-gap"><summary>高级：批量编辑计划 JSON</summary><form id="plan-form"><p class="note">JSON 数组；任务包含 id、goal、dependencies 和可选 success_contains、mode（reason / explore）、priority。</p><textarea id="plan-json" class="editor" required spellcheck="false">${json(p.tasks||[])}</textarea><div class="buttons">${btn('plan-edit','载入当前计划')}<button class="primary">保存计划</button></div></form></details></section><section>${workerPanel(s.snap)}</section></div>`}
function assets(s){const list=s.snap.assets||[],cov=s.snap.coverage||{},kinds=['discovered','in_progress','observed','verified','negative','failed','uncertain'];return `${selector(s)}<section class="exploration-section"><div class="toolbar"><div><h2>探索链路</h2><p class="note">研究目标、探索方向、观测记录与登记发现</p></div><div class="buttons">${btn('open-evidence','查看证据','data-tab="evidence"')}${btn('open-evidence','查看原始产物','data-tab="artifacts"')}</div></div>${explorationGraph(s)}<p class="note">点击节点阅读内容与关联关系；从探索方向进入对应子运行。</p></section>${stats([[cov.total??list.length,'范围内资产'],[cov.verified??0,'已验证'],[cov.negative??0,'阴性'],[cov.uncovered??0,'待覆盖']])}<p class="note">分母为本运行范围内已登记资产；排除 ${cov.excluded||0} 项。验证与阴性分开统计，完成运行不会自动改变覆盖状态。</p><details class="request-details"><summary>层级覆盖统计与待测清单</summary><pre>${json(cov)}</pre></details><div class="toolbar graph-toolbar section-gap"><h2>资产覆盖图</h2><label>查找节点<input id="graph-search" type="search" placeholder="资产、动作、证据或任务 ID…"></label>${btn('graph-locate','定位下一个')}<label>突出覆盖状态<select id="graph-filter" data-ephemeral="true"><option value="">全部状态</option>${kinds.map(k=>`<option value="${k}" ${s.graphFilter===k?'selected':''}>${label(k)}</option>`).join('')}</select></label><span id="graph-match-count" class="note" role="status"></span></div><details open class="graph-section"><summary>展开 / 收起覆盖图</summary>${assetGraph(s)}</details><p class="note">选择节点查看来源、谓词与证据。连线对应已登记的资产关系。</p><div class="table-wrap"><table class="data-table"><thead><tr><th>资产 / 类型</th><th>资产值</th><th>覆盖状态</th><th>证据</th></tr></thead><tbody>${list.map(a=>`<tr><td>${btn('asset-detail',esc(a.id),`data-id="${esc(a.id)}"`)} ${btn('asset-edit','编辑',`data-id="${esc(a.id)}"`)}<br>${esc(label(a.kind))}</td><td>${esc(a.value)}</td><td>${status(a.coverage)}</td><td>${a.source_run_id&&a.source_run_id!==s.selected?btn('select','来源运行 ↗',`data-id="${esc(a.source_run_id)}"`):evidenceLinks(a.evidence_ids)}</td></tr>`).join('')||'<tr><td colspan="4">尚未登记资产。展开下方表单，添加本运行需要覆盖的资产。</td></tr>'}</tbody></table></div><details id="asset-editor" class="section-gap"><summary>登记 / 更新资产与关系</summary><div class="split"><form id="asset-form" class="asset-form"><div class="form-row">${field('asset-id','资产 ID','',true)}${field('asset-kind','类型','host',true)}${field('asset-value','值','',true)}</div><div class="form-row"><label>覆盖状态<select id="asset-coverage">${kinds.map(k=>`<option value="${k}">${label(k)}</option>`).join('')}</select></label>${field('asset-predicate','验证谓词')}</div><div class="form-row">${field('asset-parent','上级资产 ID')}${field('asset-source','证据来源子运行 ID')}<label>范围<select id="asset-scope"><option value="included">范围内</option><option value="excluded">范围外</option></select></label></div>${field('asset-evidence','证据 ID（逗号分隔）')}<button class="section-gap">保存资产</button></form><datalist id="asset-ids">${list.map(a=>`<option value="${esc(a.id)}">${esc(a.value)}</option>`).join('')}</datalist><datalist id="evidence-ids">${(s.snap.evidence||[]).map(e=>`<option value="${esc(e.id)}">${esc(e.type)}</option>`).join('')}</datalist><form id="relation-form" class="asset-form"><div class="form-row"><label>来源资产 ID<input id="relation-from" list="asset-ids" required></label><label>目标资产 ID<input id="relation-to" list="asset-ids" required></label></div>${field('relation-kind','关系类型','contains',true)}<label>关系证据 ID（单项可选，多项逗号分隔）<input id="relation-evidence" list="evidence-ids"></label><button class="section-gap">保存关系</button></form></div></details>`}
function evidence(s){
  if(s.evidenceTab==='artifacts')return selector(s)+`<p class="note">最终总结：${finalReportStatus(s.snap)}</p>`+artifactsPanel(s.snap);
  if(s.evidenceTab==='result')return selector(s)+resultPanel(s.snap);
  if(s.catalogMode!=='records')return selector(s)+`<section id="record-panel-evidence" role="tabpanel" aria-labelledby="${s.embedded?'task-tab-evidence':'page-title'}"><div id="evidence-records" tabindex="-1">${chainPanel(s,s.snap.run.id)}</div></section>`;
  const snap=s.snap,tab=s.evidenceTab||'evidence',query=(s.evidenceQuery||'').trim().toLowerCase(),visible=(snap.evidence||[]).map(e=>({e,p:evidencePresentation(e,snap)})).filter(({e,p})=>((s.evidenceRelation||'report')==='all'||((s.evidenceRelation||'report')==='report')===p.reportRelated)&&(!s.evidenceStatus||e.verification===s.evidenceStatus)&&(!query||JSON.stringify([e,p]).toLowerCase().includes(query))),artifacts=(snap.actions||[]).flatMap(a=>(a.result?.artifacts||[]).map(ref=>({...ref,call_id:a.call_id})));
  return `${selector(s)}<div class="toolbar"><div><h2>证据与产物</h2><p class="note">同页切换结论、证据和原始产物；搜索条件会保留。</p></div>${btn('export','证据 JSON ↓','data-format="evidence"')}</div><div class="tabs record-tabs" ${s.embedded?'hidden':''} role="tablist" aria-label="证据与产物分区">${[['result','验证结论'],['evidence',`证据（${(snap.evidence||[]).length}）`],['artifacts',`原始产物（${artifacts.length}）`]].map(([key,text])=>btn('evidence-tab',text,`data-tab="${key}" id="record-tab-${key}" role="tab" aria-selected="${tab===key}" aria-controls="record-panel-${key}"`)).join('')}</div>
  <section id="record-panel-evidence" role="tabpanel" aria-labelledby="record-tab-evidence" ${tab==='evidence'?'':'hidden'}><div id="evidence-records" tabindex="-1" class="toolbar"><label>记录范围<select id="evidence-relation" data-ephemeral="true">${[["report","报告引用"],["unlinked","未关联执行记录"],["all","全部记录"]].map(([key,text])=>`<option value="${key}" ${(s.evidenceRelation||"report")===key?"selected":""}>${text}</option>`).join("")}</select></label><label>搜索证据<input id="evidence-query" data-ephemeral="true" type="search" value="${esc(s.evidenceQuery||'')}" placeholder="内容、ID、调用或哈希…"></label><label>验证状态<select id="evidence-status" data-ephemeral="true"><option value="">全部状态</option>${[...new Set((snap.evidence||[]).map(e=>e.verification))].map(value=>`<option value="${esc(value)}" ${s.evidenceStatus===value?'selected':''}>${label(value)}</option>`).join('')}</select></label><span class="note">匹配 ${visible.length} / ${(snap.evidence||[]).length}</span></div>${visible.map(({e,p})=>evidenceCard(e,snap,p)).join('')||empty((snap.evidence||[]).length?'没有匹配证据':'尚无证据',(snap.evidence||[]).length?'默认只显示报告引用。可切换记录范围查看未关联执行记录，或调整筛选。':'报告引用执行记录后，证据及其来源状态会出现在这里。')}</section>
`;

}
function events(s){return `${selector(s)}${eventHistory(s)}`}
export function renderPage(s){if(s.page==='overview')return overview(s);if(s.page==='settings')return settings(s);if(s.page==='history')return history(s);if(s.page==='evidence')return evidenceManager(s);if(!s.snap)return empty('先选择一个运行','在任务中枢创建任务，或从运行档案中选择。')+'<div class="buttons section-gap"><a href="#overview">创建任务 →</a><a href="#history">选择运行档案 ↗</a></div>';return ({planner,assets,evidence,events}[s.page]||overview)(s)}
