import {esc,label,status,btn,evidenceLinks,field} from './ui.js';
import {sourceLabel} from './evidence.js';
import {mountExploration} from './exploration.js';

// ARTEX dd57f6b: findings-tab.tsx / assets-tab.tsx and finding-severity.ts
// (AGPL-3.0): task-scoped searchable lists, compact severity and source columns.
// Sapper 7b75e6f lib/view_template.html and Cairn 8e7e0ea server/static/index.html
// supply graph context, not an asset/finding catalog. This remains a read-only
// view of Trace Snapshot, with no new catalog store or execution decisions.
const severities={critical:'严重',high:'高危',medium:'中危',low:'低危',info:'信息'};
const findingStates={submitted:'待审阅',reviewed:'审阅通过',reproduced:'已复测',rejected:'审阅未通过',needs_evidence:'待补证据',invalid:'来源失效'};
const triageStates={open:'待处置',accepted:'已确认',fixed:'已修复',dismissed:'已排除'};
const coverageStates=['discovered','in_progress','observed','verified','negative','failed','uncertain'];
const references=item=>[...new Set([...(item.evidence_ids||[]),...(item.references||[]).map(r=>r.id)].filter(Boolean))];
const option=(value,text)=>`<option value="${esc(value)}">${esc(text)}</option>`;
const rowAttributes=(text,values)=>`data-research-row data-research-text="${esc(text.toLowerCase())}" data-research-values="${esc(JSON.stringify(values))}"`;
const workbenchViews=new Map(),mountedWorkbenches=new WeakSet(),mountedCoverageCanvases=new WeakSet();
let assetEditNavigationMounted=false;
const workbenchState=root=>{
  const run=root.dataset.researchRun;
  let state=workbenchViews.get(run);
  if(!state){state={tab:'findings',filters:new Map(),coverageScroll:null};workbenchViews.set(run,state)}
  workbenchViews.delete(run);workbenchViews.set(run,state);
  if(workbenchViews.size>48)workbenchViews.delete(workbenchViews.keys().next().value);
  return state;
};
const matchingElements=(root,selector)=>[...(root.matches?.(selector)?[root]:[]),...root.querySelectorAll(selector)];

export function activateResearchTab(root,key,captureCurrent=false){
  const next=root.querySelector(`[data-research-panel="${key}"]`);
  if(!next)return;
  const state=workbenchState(root),current=root.querySelector('[data-research-panel]:not([hidden])');
  if(current&&current!==next&&captureCurrent){
    for(const control of current.querySelectorAll('[data-research-search],[data-research-filter],#graph-search'))state.filters.set(`${current.dataset.researchPanel}:${control.id}`,control.value);
    const canvas=current.querySelector('.graph-section .graph-shell');
    if(current.dataset.researchPanel==='coverage'&&canvas)state.coverageScroll={left:canvas.scrollLeft,top:canvas.scrollTop};
  }
  state.tab=key;
  for(const panel of root.querySelectorAll('[data-research-panel]'))panel.hidden=panel!==next;
  for(const tab of root.querySelectorAll('[data-research-tab]')){
    const selected=tab.dataset.researchTab===key;
    tab.setAttribute('aria-selected',String(selected));tab.tabIndex=selected?0:-1;
  }
  for(const control of next.querySelectorAll('[data-research-search],[data-research-filter],#graph-search')){
    const saved=state.filters.get(`${key}:${control.id}`);
    if(saved===undefined)continue;
    control.value=control.tagName==='SELECT'&&![...control.options].some(option=>option.value===saved)?'':saved;
  }
  for(const catalog of next.querySelectorAll('[data-research-catalog]'))filterResearchCatalog(catalog);
  if(key==='coverage'){
    const canvas=next.querySelector('.graph-section .graph-shell');
    if(canvas){
      const firstMount=!mountedCoverageCanvases.has(canvas);
      if(firstMount){
        mountedCoverageCanvases.add(canvas);
        canvas.addEventListener('scroll',()=>{
          if(!next.hidden&&root.isConnected!==false)state.coverageScroll={left:canvas.scrollLeft,top:canvas.scrollTop};
        },{passive:true});
      }
      if((current!==next||firstMount)&&state.coverageScroll){canvas.scrollLeft=state.coverageScroll.left;canvas.scrollTop=state.coverageScroll.top}
    }
    const query=(next.querySelector('#graph-search')?.value||'').trim().toLowerCase(),nodes=[...next.querySelectorAll('[data-node-search]')],matches=nodes.filter(node=>query&&node.dataset.nodeSearch.includes(query));
    nodes.forEach(node=>node.classList.toggle('search-match',matches.includes(node)));
    const count=next.querySelector('#graph-match-count');if(count)count.textContent=query?`匹配 ${matches.length} 个节点`:'按名称、值或完整 ID 定位，保留上下游关系';
  }
  if(key==='exploration'||current?.dataset.researchPanel==='exploration')mountExploration();
}

export function prepareResearchExpansion(state,trigger){
  if(trigger.dataset.command!=='expand'||!trigger.dataset.run)return false;
  const history=trigger.closest?.('[data-history-sequence]')?.dataset;
  if(history)state.replaySequence=Number(history.historySequence);
  else if(trigger.dataset.current==='true'){state.replaySnapshot=null;state.replaySequence=undefined}
  return true;
}

export function researchHeader(s){
  const snap=s.snap,assets=snap.assets||[],findings=snap.findings||[],relations=snap.relations||[];
  return `<header class="research-header"><div><p class="eyebrow">TASK RESEARCH</p><h2>发现与探索</h2></div><div class="research-counts" aria-label="已载入研究记录"><span><b>${findings.length}</b>发现</span><span><b>${assets.length}</b>资产</span><span><b>${relations.length}</b>关系</span></div></header>`;
}

export function researchWorkbench(s,panels){
  const run=esc(s.snap.run.id);
  return `<div class="research-workbench" data-research-workbench data-research-run="${run}"><div class="research-tabs" role="tablist" aria-label="发现与探索视图">${panels.map(panel=>`<button id="research-tab-${panel.key}" class="research-tab" type="button" role="tab" aria-controls="research-panel-${panel.key}" aria-selected="${panel.key==='findings'?'true':'false'}" tabindex="${panel.key==='findings'?'0':'-1'}" data-research-tab="${panel.key}"><span>${esc(panel.label)}</span><b>${esc(panel.count)}</b></button>`).join('')}</div>${panels.map(panel=>`<section id="research-panel-${panel.key}" class="research-panel" role="tabpanel" tabindex="0" aria-labelledby="research-tab-${panel.key}" data-research-panel="${panel.key}" ${panel.key==='findings'?'':'hidden'}>${panel.content}</section>`).join('')}</div>`;
}

function sourceEvidence(snap,item){
  const source=item.source_run_id||snap.run.id;
  const ids=references(item).map(id=>source!==snap.run.id&&!id.includes('/')?source+'/'+id:id);
  return evidenceLinks(ids)||'<span class="note">未关联证据</span>';
}

function catalogTools(kind,queryLabel,placeholder,filters,count){
  return `<div class="research-tools"><label>${esc(queryLabel)}<input id="research-${kind}-search" data-research-search type="search" placeholder="${esc(placeholder)}"></label>${filters.map(([field,title,options])=>`<label>${esc(title)}<select id="research-${kind}-${field}" data-research-filter="${field}">${option('','全部')}${options.map(([value,text])=>option(value,text)).join('')}</select></label>`).join('')}<output data-research-count role="status">${count} / ${count} 项</output></div>`;
}

export function researchFindings(s){
  const snap=s.snap,list=snap.findings||[];
  const totals=Object.entries(severities).map(([key,title])=>{
    const count=list.filter(f=>f.severity===key).length;
    return `<span class="research-severity" data-severity="${key}"><i aria-hidden="true"></i>${title}<b>${count}</b></span>`;
  }).join('');
  return `<section class="research-catalog section-gap" data-research-catalog="findings" aria-labelledby="research-findings-title"><div class="toolbar"><div><p class="eyebrow">01 / FINDINGS</p><h2 id="research-findings-title">发现</h2></div><div class="research-severities" aria-label="已载入发现严重程度">${totals}</div></div>
    <p class="note">登记、审阅、复测和处置独立记录。点击发现查看完整内容，并沿引用追踪相关资产。</p>
    ${catalogTools('findings','查找发现','标题、影响、根因或发现 ID…',[
      ['severity','严重程度',Object.entries(severities)],['state','发现状态',Object.entries(findingStates)],
    ],list.length)}
    <div class="table-wrap"><table class="data-table research-table"><thead><tr><th>发现 / 严重程度</th><th>状态 / 处置</th><th>来源 / 引用</th></tr></thead><tbody>${list.map(f=>`<tr ${rowAttributes([f.id,f.title,f.impact,f.root_cause,f.remediation].join(' '),{severity:f.severity,state:f.status})}><td><div class="research-row-title"><span class="research-severity" data-severity="${esc(f.severity)}">${esc(severities[f.severity]||f.severity||'未记录')}</span>${btn('exploration-detail',esc(f.title),`data-current="true" data-id="${esc('finding:'+f.id)}"`)}</div><p class="research-row-summary">${esc(f.impact||'尚未记录影响')}</p><small class="mono">${esc(f.id)}</small></td><td><span>${esc(findingStates[f.status]||f.status||'未记录')}</span><p class="note">${esc(triageStates[f.triage]||f.triage||'未记录处置')}</p></td><td><p class="note">${esc(sourceLabel(f.source_status))}</p><div class="buttons">${sourceEvidence(snap,f)}</div></td></tr>`).join('')}</tbody></table></div>
    <p class="research-empty note" data-research-empty ${list.length?'hidden':''}>${list.length?'没有匹配发现；更换搜索或筛选条件。':'尚未登记发现。后续登记记录将直接显示在这里。'}</p>
  </section>`;
}

export function researchAssetRegistration(s,kinds){
  const list=s.snap.assets||[];
  return `<details id="asset-editor" class="research-registration"><summary>登记资产与关系</summary><div class="split"><form id="asset-form" class="asset-form"><div class="form-row">${field('asset-id','资产 ID','',true)}${field('asset-kind','类型','host',true)}${field('asset-value','值','',true)}</div><div class="form-row"><label>覆盖状态<select id="asset-coverage">${kinds.map(k=>`<option value="${k}">${label(k)}</option>`).join('')}</select></label>${field('asset-predicate','验证谓词')}</div><div class="form-row">${field('asset-parent','上级资产 ID')}${field('asset-source','证据来源子运行 ID')}<label>范围<select id="asset-scope"><option value="included">范围内</option><option value="excluded">范围外</option></select></label></div>${field('asset-evidence','证据 ID（逗号分隔）')}<button class="section-gap">保存资产</button></form><datalist id="asset-ids">${list.map(a=>`<option value="${esc(a.id)}">${esc(a.value)}</option>`).join('')}</datalist><datalist id="evidence-ids">${(s.snap.evidence||[]).map(e=>`<option value="${esc(e.id)}">${esc(e.type)}</option>`).join('')}</datalist><form id="relation-form" class="asset-form"><div class="form-row"><label>来源资产 ID<input id="relation-from" list="asset-ids" required></label><label>目标资产 ID<input id="relation-to" list="asset-ids" required></label></div>${field('relation-kind','关系类型','contains',true)}<label>关系证据 ID（单项可选，多项逗号分隔）<input id="relation-evidence" list="evidence-ids"></label><button class="section-gap">保存关系</button></form></div></details>`;
}

export function researchAssetCatalog(s){
  const snap=s.snap,list=snap.assets||[],relations=snap.relations||[],types=[...new Set(list.map(a=>a.kind))],degree=new Map();
  for(const relation of relations)for(const id of new Set([relation.from,relation.to]))degree.set(id,(degree.get(id)||0)+1);
  return `<section class="research-catalog section-gap" data-research-catalog="assets" aria-labelledby="research-assets-title"><div class="toolbar"><div><p class="eyebrow">02 / ASSETS</p><h2 id="research-assets-title">资产</h2></div><span class="note">已载入 ${list.length} 项 · ${types.length} 种类型</span></div>
    ${catalogTools('assets','查找资产','资产值、类型、ID 或来源运行…',[
      ['kind','资产类型',types.map(k=>[k,label(k)])],['coverage','覆盖状态',coverageStates.map(k=>[k,label(k)])],['scope','范围',[['included','范围内'],['excluded','范围外']]],
    ],list.length)}
    <div class="table-wrap"><table class="data-table research-table"><thead><tr><th>资产 / 类型</th><th>资产值 / 关系</th><th>覆盖 / 范围</th><th>来源 / 引用</th></tr></thead><tbody>${list.map(a=>{
      const source=a.source_run_id||snap.run.id,linked=degree.get(a.id)||0;
      return `<tr ${rowAttributes([a.id,a.kind,label(a.kind),a.value,source,a.source_task_id].join(' '),{kind:a.kind,coverage:a.coverage,scope:a.scope||'included'})}><td>${btn('asset-detail',esc(a.id),`data-id="${esc(a.id)}"`)}<p class="note">${esc(label(a.kind))}</p></td><td><strong class="research-asset-value">${esc(a.value)}</strong><p class="note">${a.parent_id?'上级 '+esc(a.parent_id)+' · ':''}${linked} 条登记关系</p><div class="buttons">${btn('exploration-detail','查看交叉链路',`data-current="true" data-id="${esc('asset:'+a.id)}"`)}${btn('asset-edit','编辑',`data-id="${esc(a.id)}"`)}</div></td><td>${status(a.coverage)}<p class="note">${esc(label(a.scope||'included'))}</p></td><td><p class="mono note">${esc(source)}</p>${a.source_task_id?`<p class="note">方向 ${esc(a.source_task_id)}</p>`:''}<div class="buttons">${sourceEvidence(snap,a)}${source!==snap.run.id?btn('select','来源运行 ↗',`data-id="${esc(source)}"`):''}</div></td></tr>`;
    }).join('')}</tbody></table></div>
    <p class="research-empty note" data-research-empty ${list.length?'hidden':''}>${list.length?'没有匹配资产；更换搜索或筛选条件。':'尚未登记资产。展开上方“登记资产与关系”入口，添加本运行需要覆盖的资产。'}</p>
  </section>`;
}

export function matchesResearchRow(text,values,query,filters){
  return text.includes(query.trim().toLowerCase())&&filters.every(([field,value])=>!value||values[field]===value);
}

export function filterResearchCatalog(element){
  const root=element.closest('[data-research-catalog]');
  if(!root)return;
  const query=root.querySelector('[data-research-search]').value;
  const filters=[...root.querySelectorAll('[data-research-filter]')].map(el=>[el.dataset.researchFilter,el.value]);
  const rows=[...root.querySelectorAll('[data-research-row]')];let shown=0;
  for(const row of rows){
    row.hidden=!matchesResearchRow(row.dataset.researchText,JSON.parse(row.dataset.researchValues),query,filters);
    if(!row.hidden)shown++;
  }
  root.querySelector('[data-research-count]').textContent=`${shown} / ${rows.length} 项`;
  root.querySelector('[data-research-empty]').hidden=shown!==0;
}

export function mountResearchCatalog(root=document){
  const workbenches=matchingElements(root,'[data-research-workbench]');
  for(const workbench of workbenches){
    const state=workbenchState(workbench);
    const panel=workbench.querySelector(`[data-research-panel="${state.tab}"]`);
    if(!panel)state.tab='findings';
    if(!mountedWorkbenches.has(workbench)){
      mountedWorkbenches.add(workbench);
      workbench.addEventListener('click',event=>{
        const tab=event.target.closest?.('[data-research-tab]');
        if(tab&&workbench.contains(tab))activateResearchTab(workbench,tab.dataset.researchTab,true);
      });
      workbench.addEventListener('input',event=>{
        const control=event.target;
        const panel=control.closest?.('[data-research-panel]');
        if(panel&&(control.matches('[data-research-search],[data-research-filter]')||control.id==='graph-search'))workbenchState(workbench).filters.set(`${panel.dataset.researchPanel}:${control.id}`,control.value);
      });
      workbench.addEventListener('change',event=>{
        const control=event.target,panel=control.closest?.('[data-research-panel]');
        if(panel&&control.matches('[data-research-search],[data-research-filter]'))workbenchState(workbench).filters.set(`${panel.dataset.researchPanel}:${control.id}`,control.value);
        if(panel?.dataset.researchPanel==='coverage'&&control.id==='graph-filter'){
          const canvas=panel.querySelector('.graph-section .graph-shell');
          if(canvas)workbenchState(workbench).coverageScroll={left:canvas.scrollLeft,top:canvas.scrollTop};
        }
      });
      workbench.addEventListener('keydown',event=>{
        const tab=event.target.closest?.('[data-research-tab]');if(!tab||!['ArrowLeft','ArrowRight','Home','End'].includes(event.key))return;
        const tabs=[...workbench.querySelectorAll('[data-research-tab]')],index=tabs.indexOf(tab),next=event.key==='Home'?0:event.key==='End'?tabs.length-1:(index+(event.key==='ArrowRight'?1:-1)+tabs.length)%tabs.length;
        event.preventDefault();tabs[next].focus();activateResearchTab(workbench,tabs[next].dataset.researchTab,true);
      });
    }
    for(const tab of workbench.querySelectorAll('[data-research-tab]')){
      const selected=tab.dataset.researchTab===state.tab;tab.setAttribute('aria-selected',String(selected));tab.tabIndex=selected?0:-1;
    }
    activateResearchTab(workbench,state.tab);
  }
  for(const catalog of matchingElements(root,'[data-research-catalog]'))filterResearchCatalog(catalog);
  if(!assetEditNavigationMounted&&typeof document!=='undefined'){
    assetEditNavigationMounted=true;
    document.addEventListener('click',event=>{
      const trigger=event.target.closest?.('#detail-dialog [data-action="asset-edit"]');
      const workbench=document.querySelector('#page [data-research-workbench]');
      if(trigger&&workbench)activateResearchTab(workbench,'assets',true);
    },true);
  }
}
