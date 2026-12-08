import {esc,empty,label,btn} from './ui.js';
import {explorationData,explorationProjection,explorationGeometry,explorationViewStyle,childReportCounts,workProgressSummary} from './exploration.js';

// Layout uses persisted identities only. Edges express exact ledger references.
function graph(nodes,edges,label,viewStyle='',run=''){
  if(!nodes.length)return empty('暂无可追溯节点','执行动作或登记资产后，此处显示真实关系。');
  let positions=new Map();const columns=new Map(),preview=label==='workspace-lineage';
  for(const n of nodes){const row=columns.get(n.column)||0;columns.set(n.column,row+1);positions.set(n.id,{x:24+n.column*252,y:28+row*92})}
  let width=(Math.max(...columns.keys())+1)*252+20,height=Math.max(...columns.values())*92+35;
  let routes;
  if(preview)({positions,width,height,routes}=explorationGeometry(run,nodes,edges,true));
  return `<div class="graph-shell" data-scroll="${label}" ${preview?`tabindex="0" style="${viewStyle}" aria-label="探索简图，拖动空白平移，右下角调整尺寸"`:''}><svg width="${width}" height="${height}" viewBox="0 0 ${width} ${height}" role="group" aria-label="${label==='asset-coverage'?'资产覆盖关系图':'运行探索链路图'}"><defs><marker id="arrow-${label}" markerWidth="7" markerHeight="7" refX="6" refY="3" orient="auto"><path d="M0,0 L6,3 L0,6" fill="#a9a391"/></marker></defs>${edges.map((e,i)=>{
    const a=positions.get(e.from),b=positions.get(e.to);if(!a||!b)return '';
    const x=a.x+212,y=a.y+28,tx=b.x,ty=b.y+28;
    const d=routes?.[i].d||`M${x} ${y} C${x+24} ${y},${tx-24} ${ty},${tx} ${ty}`;
    if(preview)return `<g id="${esc('preview-edge-'+run+'-'+encodeURIComponent(JSON.stringify([e.from,e.to,e.relation])))}" class="exploration-edge ${routes[i].detour?'detour':''}" data-action="exploration-chain" data-from="${esc(e.from)}" data-to="${esc(e.to)}" data-relation="${esc(e.label)}" role="button" tabindex="0" aria-label="高亮链路：${esc(e.label)}" aria-pressed="false"><path class="edge-hit" d="${d}"/><path class="edge-line" d="${d}" marker-end="url(#arrow-${label})"/><title>${esc(e.label)}</title></g>`;
    return `<path class="edge" d="${d}" marker-end="url(#arrow-${label})"><title>${esc(e.label)}</title></path>`;
  }).join('')}${nodes.map(n=>{
    const p=positions.get(n.id),title=Array.from(n.title),subtitle=Array.from(n.subtitle||'');return `<a id="${esc(label+'-node-'+encodeURIComponent(n.id))}" href="#${n.page||'assets'}" data-action="${n.action}" ${n.attrs||''} ${preview?`data-chain-node="${esc(n.id)}" data-chain-title="${esc(n.title)}"`:''} data-node-search="${esc([n.id,n.title,n.subtitle].join(' ').toLowerCase())}" class="${esc(n.status||'')}" aria-label="${esc(n.title)}"><g transform="translate(${p.x},${p.y})"><rect class="node-box" width="212" height="58"/><text x="12" y="21">${esc(title.length>25?title.slice(0,24).join('')+'…':n.title)}</text><text class="graph-small" x="12" y="42">${esc(subtitle.length>28?subtitle.slice(0,27).join('')+'…':n.subtitle||'')}</text><title>${esc(n.title+' / '+(n.subtitle||''))}</title></g></a>`
  }).join('')}</svg></div>`;
}
export function assetGraph(s){
  const assets=s.snap.assets||[],ids=new Set(assets.map(a=>a.id));
  const edges=(s.snap.relations||[]).map(r=>({from:r.from,to:r.to,label:({contains:'包含',links_to:'指向',depends_on:'依赖',resolves_to:'解析到'})[r.kind]||r.kind}));
  for(const a of assets)if(a.parent_id)edges.push({from:a.parent_id,to:a.id,label:'上级资产'});
  const incoming=new Map(assets.map(a=>[a.id,0])),children=new Map(),depth=new Map();
  for(const e of edges){if(!ids.has(e.from)||!ids.has(e.to))continue;incoming.set(e.to,incoming.get(e.to)+1);if(!children.has(e.from))children.set(e.from,[]);children.get(e.from).push(e.to)}
  const ready=assets.filter(a=>!incoming.get(a.id)).map(a=>a.id);
  for(const id of ready)depth.set(id,0);
  for(let i=0;i<ready.length;i++){const id=ready[i];for(const child of children.get(id)||[]){depth.set(child,Math.max(depth.get(child)||0,depth.get(id)+1));incoming.set(child,incoming.get(child)-1);if(!incoming.get(child))ready.push(child)}}
  // Cyclic components stay in one column; actual edges remain visible.
  const nodes=assets.map(a=>({id:a.id,column:incoming.get(a.id)?0:depth.get(a.id)||0,title:a.value,subtitle:`${label(a.kind)} / ${label(a.coverage)}`,status:[a.coverage,s.graphFilter?(a.coverage===s.graphFilter?'coverage-match':'coverage-muted'):''].join(' '),action:'asset-detail',attrs:`data-id="${esc(a.id)}"`}));
  const note=s.graphFilter&&!assets.some(a=>a.coverage===s.graphFilter)?'<p class="note" role="status">没有匹配的资产；仍显示全部上下游关系。</p>':'';
  return note+graph(nodes,edges,'asset-coverage');
}
export {explorationGraph} from './exploration.js';

// Workspace already has the plan and source-pinned child receipts. Reuse those
// references without loading full evidence/assets or creating a second ledger.
export function explorationPreview(snap){
  const all=explorationData(snap),mainline=explorationProjection(all,{taskLimit:8});
  const tasks=all.nodes.filter(n=>n.kind==='intent'),shown=mainline.nodes.filter(n=>n.kind==='intent');
  const nodes=mainline.nodes.map(n=>({id:n.id,column:0,title:n.title,subtitle:n.kindLabel+' · '+n.state,status:n.kind,action:'exploration-detail',attrs:`data-current="true" data-id="${esc(n.id)}"`,page:'activity'}));
  const edges=mainline.edges.map(e=>({...e,label:e.relation}));
  return `<div class="exploration-preview" data-exploration-run="${esc(snap.run.id)}" data-exploration-preview="true" aria-label="探索链路简图"><div class="exploration-selection"><span class="note">点击连线高亮 · 右下角拖动尺寸</span>${btn('exploration-control','清除高亮','data-command="clear"')}</div>${graph(nodes,edges,'workspace-lineage',explorationViewStyle(snap.run.id,true),snap.run.id)}</div><p class="note">当前快照：${tasks.length} 个方向 · ${childReportCounts(snap)}；简图显示 ${shown.length} 个当前方向；省略 ${tasks.length-shown.length} 个方向。${workProgressSummary(snap.plan?.work_progress)}默认当前方向与结论及引用来源；工作项、判据、回执和历史按需读取，完整探索图保留全量视图和搜索。拖动空白平移；连线只表示已保存的关系。</p>`;

}
