import {esc,empty,label,btn} from './ui.js';
import {explorationData,explorationProjection,explorationGeometry,explorationViewStyle,childReportCounts,workProgressSummary} from './exploration.js';
import {assetRelations,relationLegend,relationMarkers,relationEdge} from './graph-relations.js';

// Layout uses persisted identities only. Edges express exact ledger references.
function graph(nodes,edges,label,viewStyle='',run=''){
  if(!nodes.length)return empty('暂无可追溯节点','执行动作或登记资产后，此处显示真实关系。');
  const preview=label==='workspace-lineage',scope=preview?'preview':'asset-coverage';
  const {positions,width,height,routes}=explorationGeometry(run,nodes,edges,true);
  return `${relationLegend()}<div class="graph-shell" data-scroll="${label}" ${preview?`tabindex="0" style="${viewStyle}" aria-label="探索简图，拖动空白平移，右下角调整尺寸"`:''}><svg width="${width}" height="${height}" viewBox="0 0 ${width} ${height}" role="group" aria-label="${preview?'运行探索链路图':'资产覆盖关系图'}">${relationMarkers(scope)}
    ${edges.map((e,i)=>relationEdge(scope,run,e,routes[i])).join('')}${nodes.map(n=>{
    const p=positions.get(n.id),title=Array.from(n.title),subtitle=Array.from(n.subtitle||'');return `<a id="${esc(label+'-node-'+encodeURIComponent(n.id))}" href="#${n.page||'assets'}" data-action="${n.action}" ${n.attrs||''} ${preview?`data-chain-node="${esc(n.id)}" data-chain-title="${esc(n.title)}"`:''} data-node-search="${esc([n.id,n.title,n.subtitle].join(' ').toLowerCase())}" class="${esc(n.status||'')}" aria-label="${esc(n.title)}"><g transform="translate(${p.x},${p.y})"><rect class="node-box" width="212" height="58"/><text x="12" y="21">${esc(title.length>25?title.slice(0,24).join('')+'…':n.title)}</text><text class="graph-small" x="12" y="42">${esc(subtitle.length>28?subtitle.slice(0,27).join('')+'…':n.subtitle||'')}</text><title>${esc(n.title+' / '+(n.subtitle||''))}</title></g></a>`
  }).join('')}</svg></div>`;
}
export function assetGraph(s){
  // ARTEX dd57f6b coverage-graph-tab.tsx:845-878 (AGPL-3.0) retains only
  // visible endpoints. Trace already stores parent → child; do not invert it.
  const assets=s.snap.assets||[],{edges}=assetRelations(s.snap);
  const nodes=assets.map(a=>({id:a.id,title:a.value||a.id,subtitle:`${label(a.kind)} / ${label(a.coverage)}`,status:[a.coverage,s.graphFilter?(a.coverage===s.graphFilter?'coverage-match':'coverage-muted'):''].join(' '),action:'asset-detail',attrs:`data-id="${esc(a.id)}"`}));
  const note=s.graphFilter&&!assets.some(a=>a.coverage===s.graphFilter)?'<p class="note" role="status">没有匹配的资产；仍显示全部上下游关系。</p>':'';
  return note+graph(nodes,edges,'asset-coverage','',s.snap.run?.id||'');
}
export {explorationGraph} from './exploration.js';

// Workspace already has the plan and source-pinned child receipts. Reuse those
// references without loading full evidence/assets or creating a second ledger.
export function explorationPreview(snap){
  const all=explorationData(snap),mainline=explorationProjection(all,{taskLimit:8});
  const tasks=all.nodes.filter(n=>n.kind==='intent'),shown=mainline.nodes.filter(n=>n.kind==='intent');
  const nodes=mainline.nodes.map(n=>({id:n.id,title:n.title,subtitle:n.kindLabel+' · '+n.state,status:n.kind,action:'exploration-detail',attrs:`data-current="true" data-id="${esc(n.id)}"`,page:'activity'}));
  return `<div class="exploration-preview" data-exploration-run="${esc(snap.run.id)}" data-exploration-preview="true" aria-label="探索链路简图"><div class="exploration-selection"><span class="note">点击连线高亮 · 右下角拖动尺寸</span>${btn('exploration-control','清除高亮','data-command="clear"')}</div>${graph(nodes,mainline.edges,'workspace-lineage',explorationViewStyle(snap.run.id,true),snap.run.id)}</div><p class="note">当前快照：${tasks.length} 个方向 · ${childReportCounts(snap)}；简图显示 ${shown.length} 个当前方向；省略 ${tasks.length-shown.length} 个方向。${workProgressSummary(snap.plan?.work_progress)}默认当前方向与结论及引用来源；工作项、判据、回执和历史按需读取，完整探索图保留全量视图和搜索。拖动空白平移；连线只表示已保存的关系。</p>`;

}
