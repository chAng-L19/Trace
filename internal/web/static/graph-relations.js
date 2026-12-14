import {esc} from './ui.js';

// ARTEX dd57f6b18a60b3831315a3395f51abc179706c7d (AGPL-3.0),
// exploration-graph.tsx:36-48,624-640,699-706: relation palette, not status.
// Sapper v2 7b75e6f lib/view_template.html:262-278,404-408 and Cairn 8e7e0ea
// server/static/index.html:2140-2184,2217-2222: retain arrow/line agreement
// and dim neighbors, not their intent-status colors or synthetic targets.
const palette={
  spawns:['#10b981','分支与层级'],
  derived_from:['#6366f1','来源与依赖'],
  yields:['#f59e0b','产出与发现'],
  proves:['#ef4444','验证引用 ≠ 通过'],
  unknown:['#94a3b8','未知关系']
};

// Only registry-defined checks and retests may use red. An arbitrary relation
// name (even "proves") is not a verification record. Keep the stored direction.
const assetKinds=new Map([
  ['contains',['包含','spawns']],['links_to',['指向','derived_from']],
  ['depends_on',['依赖','derived_from']],['resolves_to',['解析到','derived_from']],
  ['spawns',['派生','spawns']],['derived_from',['源自','derived_from']],['yields',['产出','yields']]
]);
export function assetRelations(snap){
  const assets=snap.assets||[],ids=new Set(assets.map(a=>a.id)),edges=[],missing=new Set();
  function add(from,to,relation,kind,evidenceIDs=[]){
    for(const id of [from,to])if(!ids.has(id))missing.add(id);
    if(ids.has(from)&&ids.has(to))edges.push({from,to,relation,kind,evidenceIDs});
  }
  for(const a of assets)if(a.parent_id)add(a.parent_id,a.id,'上级资产','spawns');
  for(const r of snap.relations||[]){
    const [relation,kind]=assetKinds.get(r.kind)||['未知关系 · '+(r.kind||'未登记'),'unknown'];
    add(r.from,r.to,relation,kind,r.evidence_ids||[]);
  }
  return {edges,missingAssetIDs:[...missing]};
}

export function relationLegend(){
  const entries=Object.entries(palette).map(([kind,[color,label]])=>
    `<span data-edge-kind="${kind}"><svg width="22" height="10" viewBox="0 0 22 10" aria-hidden="true"><path fill="${color}" d="M0 4h15V1l7 4-7 4V6H0Z"/></svg>${label}</span>`);
  return `<div class="graph-relation-legend" role="group" aria-label="关系线图例">${entries.join('')}</div>`;
}

export function relationMarkers(scope){
  const defs=Object.entries(palette).map(([kind,[color]])=>
    `<marker id="${scope}-arrow-${kind}" color="${color}" markerUnits="userSpaceOnUse" markerWidth="10" markerHeight="10" refX="9" refY="5" orient="auto"><path fill="${color}" d="M0 0 L10 5 L0 10 L2 5 Z"/></marker>`);
  return `<defs>${defs.join('')}</defs>`;
}

export function relationEdge(scope,run,edge,{d,x,y,detour}){
  const {from,to,relation,evidenceIDs=[]}=edge;
  const kind=Object.hasOwn(palette,edge.kind)?edge.kind:'unknown', [color,caption]=palette[kind];
  const full=scope==='exploration',interactive=scope!=='asset-coverage';
  const classes=['exploration-edge',from==='goal'?'membership':'',detour?'detour':''].filter(Boolean).join(' ');
  const identity=encodeURIComponent(JSON.stringify([from,to,relation]));
  const title=relation+' · '+caption+(evidenceIDs.length?' · 关系引用：'+evidenceIDs.join('、'):'');
  const action=interactive?`data-action="exploration-chain" role="button" tabindex="0" aria-label="高亮链路：${esc(relation)}" aria-pressed="false"`:'';
  // A compact canvas has only 40px between cards. The full name stays in
  // title, the keyboard selection and the detail, including user-defined names.
  const refs=evidenceIDs.length?`data-edge-sources="${esc(evidenceIDs.join('、'))}"`:'';
  const chars=Array.from(relation+(full&&evidenceIDs.length?' · '+evidenceIDs.length:'')),limit=full?8:4;
  const text=chars.length>limit?chars.slice(0,limit-1).join('')+'…':chars.join('');
  return `<g id="${scope}-edge-${esc(run)}-${identity}" class="${interactive?classes:'edge'}" data-edge-kind="${kind}" color="${color}" data-from="${esc(from)}" data-to="${esc(to)}" data-relation="${esc(relation)}" ${action} ${refs}${edge.live?' data-edge-live="true"':''}>
    <title>${esc(title)}</title>${interactive?`<path class="edge-hit" d="${d}"/>`:''}
    <path class="edge-line" d="${d}" stroke="${color}" marker-end="url(#${scope}-arrow-${kind})"/>
    <text x="${x}" y="${y}" text-anchor="middle" fill="${color}">${esc(text)}</text></g>`;
}
