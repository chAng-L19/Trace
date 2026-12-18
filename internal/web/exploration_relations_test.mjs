import assert from 'node:assert/strict';
import {test} from 'node:test';
import {explorationChain,explorationData,explorationGraph,explorationGeometry,explorationProjection,explorationSubset,renderExplorationDetail,resolveEvidenceReference} from './static/exploration.js';
import {assetGraph,explorationPreview} from './static/graphs.js';
import {assetRelations,relationEdge} from './static/graph-relations.js';

// Stored records only. No network, action execution, runtime or browser fixture.
const observation=id=>({id,call_id:'call-'+id,request_id:'request-'+id,type:'tool_execution',content:'{"stdout":"record"}'});
const action=id=>({call_id:'call-'+id,request_id:'request-'+id,adapter:'local',name:'read',status:'uncertain'});
const snap={
  run:{id:'root',status:'paused',goal:'Review recorded documents'},
  plan:{tasks:[{id:'one',goal:'Read notes',status:'pending'},{id:'two',goal:'Compare notes',status:'running',dependencies:['one']}]},
  actions:['same','rel-only'].map(action),evidence:['same','rel-only'].map(observation),
  assets:[
    {id:'a',value:'notes <a>',kind:'file',source_run_id:'root',source_task_id:'one',coverage:'uncertain',scope:'excluded',predicate:'tag <x>',evidence_ids:['same','root/same']},
    {id:'b',value:'notes <a>',kind:'file',source_run_id:'child',parent_id:'a',evidence_ids:['same']},
    {id:'other',value:'notes <a>',kind:'file',source_run_id:'other',evidence_ids:['same']},
    {id:'no-ref',value:'notes <a>',kind:'file',source_task_id:'one'}
  ],
  relations:[{from:'a',to:'b',kind:'contains',evidence_ids:['rel-only']},{from:'b',to:'a',kind:'depends_on'},{from:'a',to:'b',kind:'<future>"'}],
  requirements:[{id:'check',description:'Read stored check'}],checks:[{requirement_id:'check',status:'unknown',evidence_ids:['same']}],
  findings:[
    {id:'local',title:'notes <a>',status:'needs_evidence',references:[{id:'root/same',hash:'pinned-hash'}],retests:[{status:'fail',evidence_ids:['same']}]},
    {id:'remote',title:'notes <a>',status:'submitted',evidence_ids:['child/same']},
    {id:'rel',title:'notes <a>',status:'submitted',evidence_ids:['rel-only']}
  ]
};
const ids=view=>new Set(view.nodes.map(n=>n.id));
const has=(graph,from,to,kind)=>graph.edges.some(e=>e.from===from&&e.to===to&&e.kind===kind);

test('exact asset, task, relation and verification records stay distinct',()=>{
  const before=JSON.stringify(snap),graph=explorationData(snap);
  assert.match(renderExplorationDetail(snap,'asset:no-ref'),/<dt>范围<\/dt><dd>范围内<\/dd>/,'omitted scope retains existing included contract');
  assert.match(renderExplorationDetail(snap,'asset:a'),/<dt>范围<\/dt><dd>范围外<\/dd>/,'explicit excluded is preserved');

  for(const [from,to,kind] of [
    ['goal','task:one','spawns'],['task:one','task:two','derived_from'],
    ['task:one','asset:a','yields'],['task:one','asset:no-ref','yields'],
    ['evidence:same','asset:a','derived_from'],['evidence:same','finding:local','yields'],
    ['evidence:same','finding:local','proves'],['evidence:same','requirement:check','proves'],
    ['asset:a','asset:b','spawns'],['asset:b','asset:a','derived_from'],['asset:a','asset:b','unknown']
  ])assert.ok(has(graph,from,to,kind),`${from} → ${to}: ${kind}`);
  const parallel=graph.edges.filter(e=>e.from==='asset:a'&&e.to==='asset:b');
  assert.equal(parallel.length,3,'parent, contains and user-defined relation remain selectable separately');
  assert.deepEqual(parallel.find(e=>e.relation==='包含').evidenceIDs,['rel-only']);
  assert.ok(!graph.edges.some(e=>e.from==='evidence:rel-only'&&e.to.startsWith('asset:')),'relation support is not endpoint evidence');
  assert.equal(graph.edges.filter(e=>e.from==='evidence:same'&&e.to==='asset:a').length,1);
  assert.ok(graph.edges.every(e=>ids(graph).has(e.from)&&ids(graph).has(e.to)));
  assert.match(graph.nodes.find(n=>n.id==='evidence:same').state,/待核对/);
  assert.equal(graph.nodes.find(n=>n.id==='requirement:check').state,'待核对');
  assert.equal(graph.nodes.find(n=>n.id==='finding:local').state,'待补证据');
  assert.equal(JSON.stringify(snap),before);
});

test('shared citations cross between assets and findings by run and evidence ID only',()=>{
  const graph=explorationData(snap),main=ids(explorationProjection(graph));
  for(const key of ['asset:a','asset:b','external:child:same','evidence:same'])assert.ok(main.has(key),key);
  for(const key of ['asset:other','asset:no-ref','external:other:same','requirement:check'])assert.ok(!main.has(key),key);
  assert.ok(has(graph,'external:child:same','asset:b','derived_from'));
  assert.ok(has(graph,'external:other:same','asset:other','derived_from'));
  assert.ok(!has(graph,'evidence:same','asset:b','derived_from'));
  assert.notEqual(resolveEvidenceReference(snap,'a:b/c').node_id,resolveEvidenceReference(snap,'a/b:c').node_id);
  const findings=ids(explorationSubset(graph,'finding')),assets=ids(explorationSubset(graph,'asset'));
  assert.ok(findings.has('asset:a')&&findings.has('asset:b')&&!findings.has('asset:other'));
  assert.ok(assets.has('finding:local')&&assets.has('finding:remote')&&!assets.has('finding:rel'));
  const selection=explorationChain(graph.nodes,graph.edges,{from:'finding:local',to:'finding:local'});
  assert.ok(selection.active.has('asset:a')&&!selection.active.has('asset:b'),'do not walk from a shared citation to unrelated siblings');
  const remote=renderExplorationDetail(snap,'finding:remote');
  assert.match(remote,/共同引用的资产/);assert.match(remote,/data-id="asset:b"/);
  assert.doesNotMatch(remote,/data-id="asset:(a|other|no-ref)"/);
  const detail=renderExplorationDetail({...snap,history_sequence:17},'asset:a');
  for(const text of ['data-history-sequence="17"','data-action="asset-detail" data-id="a"','notes &lt;a&gt;','tag &lt;x&gt;','范围外','待核对','共同引用的发现','data-id="finding:local"','关系引用：','rel-only'])assert.ok(detail.includes(text),text);
  assert.doesNotMatch(detail,/data-id="finding:(remote|rel)"|<future>|<x>/);
  assert.match(renderExplorationDetail(snap,'finding:local'),/pinned-hash/);
  assert.match(renderExplorationDetail(snap,'asset:b'),/data-id="child\/same"/);
  assert.match(renderExplorationDetail(snap,'evidence:same'),/data-id="asset:a"/);
  assert.match(renderExplorationDetail(snap,'evidence:rel-only'),/引用此记录的资产关系/);
  assert.doesNotMatch(renderExplorationDetail(snap,'finding:rel'),/共同引用的资产/);
});

test('unloaded sources and endpoints are not upgraded or silently substituted',()=>{
  const partial={run:{id:'root'},assets:[
    {id:'a',parent_id:'absent',source_task_id:'not-loaded',evidence_ids:['lost','manual']},
    {id:'b',source_run_id:'elsewhere',evidence_ids:['lost']}
  ],relations:[{from:'a',to:'gone',kind:'contains'},{from:'a',to:'b',kind:'proves'}],
  evidence:[{...observation('lost'),run_id:'elsewhere'},{id:'manual',type:'manual_observation'}],
  findings:[{id:'pending',title:'unresolved',status:'invalid',evidence_ids:['lost']}]};
  const graph=explorationData(partial),keys=ids(graph);
  assert.deepEqual(graph.missingTaskIDs,['not-loaded']);
  assert.deepEqual(graph.missingAssetIDs,['absent','gone']);
  assert.ok(keys.has('unknown:lost')&&keys.has('unknown:manual')&&keys.has('external:elsewhere:lost'));
  assert.ok(!keys.has('evidence:lost')&&!keys.has('evidence:manual')&&!keys.has('asset:absent'));
  assert.ok(graph.edges.every(e=>keys.has(e.from)&&keys.has(e.to)&&e.kind!=='proves'));
  assert.equal(graph.reportEvidenceCount,0);
  assert.match(explorationGraph({snap:partial}),/资产引用未载入：absent、gone/);
  assert.doesNotMatch(renderExplorationDetail(partial,'unknown:lost'),/data-action="(?:evidence-detail|select)"/);
  assert.doesNotMatch(renderExplorationDetail(partial,'finding:pending'),/data-id="asset:b"/);
  assert.doesNotMatch(renderExplorationDetail(partial,'asset:a'),/data-action="evidence-detail"/);
  assert.doesNotMatch(assetGraph({snap:partial}),/NaN|Infinity|data-to="gone"/);
});

const colors={spawns:'#10b981',derived_from:'#6366f1',yields:'#f59e0b',proves:'#ef4444',unknown:'#94a3b8'};
function renderedEdges(html,scope){
  assert.match(html,/class="graph-relation-legend"/);
  assert.doesNotMatch(html,/NaN|Infinity|<future>|<x>|notes <a>/);
  for(const [kind,color] of Object.entries(colors)){
    assert.ok(html.includes(`<span data-edge-kind="${kind}"><svg`));
    assert.match(html,new RegExp(`<span data-edge-kind="${kind}"><svg[^>]*><path fill="${color}"`));
    assert.match(html,new RegExp(`<marker id="${scope}-arrow-${kind}"[^>]*><path fill="${color}"`));
  }
  const edges=[];
  for(const [,attrs,body] of html.matchAll(/<g ([^>]*data-edge-kind="[^"]+"[^>]*)>([\s\S]*?)<\/g>/g)){
    const [,kind]=attrs.match(/data-edge-kind="([^"]+)"/),color=colors[kind];
    assert.ok(color&&attrs.includes(`color="${color}"`));
    assert.ok(body.includes(`stroke="${color}" marker-end="url(#${scope}-arrow-${kind})"`));
    assert.match(body,new RegExp(`<text [^>]*fill="${color}"`));
    edges.push([...attrs.matchAll(/data-(?:from|to|relation|edge-kind)="([^"]*)"/g)].map(m=>m[1]));
  }
  assert.ok(edges.length>0);
  return edges;
}
test('full, compact and coverage SVGs share the legend, colors, arrows and labels',()=>{
  const html=explorationGraph({snap});
  assert.match(html,/data-kind="asset"/);assert.match(html,/data-kind="finding"/);
  const full=renderedEdges(html,'exploration'),preview=renderedEdges(explorationPreview(snap),'preview');
  assert.deepEqual(preview,full);
  assert.deepEqual(new Set(full.map(([kind])=>kind)),new Set(Object.keys(colors)));
  const coverage=renderedEdges(assetGraph({snap,graphFilter:'uncertain'}),'asset-coverage');
  assert.equal(coverage.length,assetRelations(snap).edges.length);
  assert.deepEqual(new Set(coverage.map(([kind])=>kind)),new Set(['spawns','derived_from','unknown']));
  const unknown=relationEdge('preview','root',{from:'x',to:'y',relation:'<new>',kind:'constructor'},{x:3,y:4,d:'M0 0 H5'});
  assert.match(unknown,/data-edge-kind="unknown"/);assert.doesNotMatch(unknown,/<new>/);
});

test('only currently running, non-replayed plan branches are eligible for motion',()=>{
  const live={...snap,run:{...snap.run,status:'running',execution_active:true}};
  for(const render of [s=>explorationGraph({snap:s}),explorationPreview]){
    const active=render(live).match(/<g [^>]*data-edge-live="true"[^>]*>/g);
    assert.equal(active?.length,1);assert.match(active[0],/data-from="goal" data-to="task:two"/);
    for(const other of [snap,{...live,history_sequence:18},{...live,run:{...live.run,execution_active:false}},{...live,run:{...live.run,execution_active:undefined}}]){
      assert.doesNotMatch(render(other),/data-edge-live=/);
    }
  }
});

test('nested detail links retain the originating snapshot even when the canvas is replaying',()=>{
  const receipt={source_run_id:'child',task_id:'one',worker_id:'w',visit:1,source_hash:'old'};
  const data={...snap,plan:{...snap.plan,work_progress:[{task_id:'one',item_id:'item',task_ids:['two']}]},
    assets:[...snap.assets,{id:'missing',value:'unloaded',evidence_ids:['absent']}],
    child_reports:[receipt,{...receipt,source_hash:'new'}]};
  const keys=['asset:a','asset:missing','finding:local','evidence:same','evidence:rel-only',
    'work:'+JSON.stringify(['one','item']),'child-report:'+JSON.stringify(['child','one','w',1])];
  for(const sequence of [undefined,0,17]){
    const source={...data,history_sequence:sequence},current=sequence===undefined;
    for(const key of keys){
      const html=renderExplorationDetail(source,key);
      const jumps=html.match(/<button [^>]*data-action="exploration-detail"[^>]*>/g)||[];
      assert.ok(jumps.length,`missing nested links for ${key}`);
      for(const jump of jumps)assert.ok(jump.includes(`data-current="${current}"`),`${key}: ${jump}`);
      if(current)assert.doesNotMatch(html,/data-history-sequence=/);
      else assert.ok(html.includes(`data-history-sequence="${sequence}"`));
      if(key==='finding:local')assert.ok(jumps.some(j=>j.includes('data-id="asset:a"')));
      if(key==='asset:a')assert.ok(jumps.some(j=>j.includes('data-id="finding:local"')));
      if(key.startsWith('child-report:'))assert.ok(jumps.some(j=>j.includes('&quot;old&quot;')),'exact receipt version stays pinned');
    }
  }
});


test('same-row parallel labels stay centered between compact cards without changing their tracks',()=>{
  const nodes=[{id:'a'},{id:'b'}],edges=[{from:'a',to:'b',relation:'上级资产'},{from:'a',to:'b',relation:'包含'}];
  const graph=explorationGeometry('compact-labels',nodes,edges,true),a=graph.positions.get('a'),b=graph.positions.get('b');
  assert.equal(a.y,b.y);
  for(const route of graph.routes)assert.equal(route.x,(a.x+212+b.x)/2);
  assert.equal(new Set(graph.routes.map(route=>route.y)).size,2,'label height retains parallel track separation');
  assert.equal(new Set(graph.routes.map(route=>route.d)).size,2,'the actual paths remain independent');
});
