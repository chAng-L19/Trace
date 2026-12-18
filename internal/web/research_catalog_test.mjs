import assert from 'node:assert/strict';
import {researchHeader,researchWorkbench,researchFindings,researchAssetCatalog,researchAssetRegistration,matchesResearchRow,filterResearchCatalog,mountResearchCatalog,activateResearchTab,prepareResearchExpansion} from './static/research-catalog.js';
import {renderExplorationDetail,mountExploration} from './static/exploration.js';

const snap={run:{id:'parent',status:'paused'},assets:[
  {id:'host-a',kind:'host',value:'<script>asset</script>',coverage:'uncertain',scope:'excluded',source_run_id:'child',source_task_id:'task-a',evidence_ids:['shared','parent/owned']},
  {id:'file-b',kind:'file',value:'fixture.txt',coverage:'observed',parent_id:'host-a',evidence_ids:['shared']},
],relations:[{from:'host-a',to:'file-b',kind:'contains'}],findings:[
  {id:'finding-a',title:'<img src=x>',severity:'high',status:'reviewed',source_status:'unknown',triage:'fixed',impact:'shared observation',root_cause:'inconsistent mapping',evidence_ids:['shared'],references:[{id:'shared',hash:'fixed'}]},
  {id:'finding-b',title:'second record',severity:'info',status:'needs_evidence',triage:'open',impact:'unconfirmed'},
]};
const s={snap,selected:'parent'},before=JSON.stringify(s);
const assets=researchAssetCatalog(s),findings=researchFindings(s),header=researchHeader(s);
assert.match(header,/发现与探索/);
assert.match(header,/2<\/b>发现/);
assert.match(assets,/data-research-catalog="assets"/);
const registration=researchAssetRegistration(s,['discovered','uncertain']);
assert.match(registration,/id="asset-form"/);
assert.match(registration,/id="relation-form"/);
assert.match(registration,/id="asset-scope"/);
const workbench=researchWorkbench(s,[{key:'findings',label:'发现',count:2,content:findings},{key:'assets',label:'资产',count:2,content:assets},{key:'exploration',label:'探索图',count:'链路',content:'graph'},{key:'coverage',label:'覆盖图',count:2,content:'coverage'}]);
assert.match(workbench,/role="tablist"/);
assert.match(workbench,/id="research-tab-findings"[^>]*aria-selected="true"/);
assert.match(workbench,/data-research-panel="findings"/);
assert.match(workbench,/data-research-panel="assets" hidden/);
assert.match(workbench,/data-research-panel="exploration" hidden/);
assert.match(workbench,/data-research-panel="coverage" hidden/);
assert.equal((workbench.match(/data-research-panel=/g)||[]).length,4);
assert.match(assets,/data-research-filter="scope"/);
assert.match(assets,/data-id="child\/shared"/,'external raw IDs stay in their actual source run');
assert.match(assets,/data-id="parent\/owned"/,'qualified evidence is not prefixed twice');
assert.match(assets,/data-current="true" data-id="asset:host-a"/,'asset opens real exploration node');
assert.match(assets,/&lt;script&gt;asset&lt;\/script&gt;/);
assert.doesNotMatch(assets,/<script>/);
assert.match(findings,/data-current="true" data-id="finding:finding-a"/);
assert.match(findings,/来源未知/);
assert.match(findings,/审阅通过/);
assert.match(findings,/已修复/,'review and triage remain separate');
assert.doesNotMatch(findings,/<img src=x>/);
assert.match(findings,/&lt;img src=x&gt;/);
assert.equal((findings.match(/data-id="shared"/g)||[]).length,1,'duplicate stored references produce one link');
assert.equal(JSON.stringify(s),before,'catalogs do not mutate snapshot or verification');
for(const render of [researchHeader,researchFindings,researchAssetCatalog])assert.ok(render({snap:{run:{id:'empty'}}}).length>0);
assert.ok(researchAssetRegistration({snap:{run:{id:'empty'},assets:[],evidence:[]}},['discovered']).length>0);
assert.match(researchAssetCatalog({snap:{run:{id:'empty'}}}),/尚未登记资产。展开上方“登记资产与关系”入口/);
assert.equal(matchesResearchRow('host a', {kind:'host',scope:'excluded'},' HOST ',[['kind','host'],['scope','excluded']]),true);
assert.equal(matchesResearchRow('host a', {kind:'host',scope:'excluded'},'', [['scope','included']]),false);
assert.equal(matchesResearchRow('host a', {kind:'host'},'unmatched',[]),false);
assert.equal(matchesResearchRow('host a', {kind:'host'},'', [['kind','']]),true);

// DOM-owned presentation state: combine search + filters, clear without data edits,
// and reapply preserved input values after the existing page reconciliation.
const query={value:'host'},filter={dataset:{researchFilter:'kind'},value:'host'},count={},empty={};
const rows=[{dataset:{researchText:'host a',researchValues:JSON.stringify({kind:'host'})}},{dataset:{researchText:'file b',researchValues:JSON.stringify({kind:'file'})}}];
const root={closest(){return this},querySelector(selector){return {'[data-research-search]':query,'[data-research-count]':count,'[data-research-empty]':empty}[selector]},querySelectorAll(selector){return {'[data-research-filter]':[filter],'[data-research-row]':rows}[selector]}};
filterResearchCatalog(root);
assert.deepEqual(rows.map(row=>row.hidden),[false,true]);assert.equal(count.textContent,'1 / 2 项');assert.equal(empty.hidden,true);
query.value='not-found';filterResearchCatalog(root);
assert.deepEqual(rows.map(row=>row.hidden),[true,true]);assert.equal(empty.hidden,false);
query.value='';filter.value='';filterResearchCatalog(root);
assert.deepEqual(rows.map(row=>row.hidden),[false,false]);assert.equal(count.textContent,'2 / 2 项');
filter.value='file';rows[0].hidden=false;rows[1].hidden=false;
mountResearchCatalog({querySelectorAll(selector){return selector==='[data-research-workbench]'?[]:selector==='[data-research-catalog]'?[root]:[]}});
assert.deepEqual(rows.map(row=>row.hidden),[true,false]);
// Detail expansion changes only the requested graph source, not the stored snapshot.
const historicalSource={...snap,events:[]},expansionState={snap,replaySnapshot:historicalSource,replaySequence:42};
assert.equal(prepareResearchExpansion(expansionState,{dataset:{command:'actual'}}),false);
assert.equal(expansionState.replaySequence,42);
assert.equal(prepareResearchExpansion(expansionState,{dataset:{command:'expand',run:'parent',current:'false'},closest:()=>({dataset:{historyRun:'parent',historySequence:'17'}})}),true);
assert.equal(expansionState.replaySequence,17,'historical expansion restores the detail cutoff rather than switching to current');
assert.equal(expansionState.replaySnapshot,historicalSource);
assert.equal(prepareResearchExpansion(expansionState,{dataset:{command:'expand',run:'parent',current:'true'},closest:()=>null}),true);
assert.equal(expansionState.replaySequence,undefined,'only explicit current expansion exits replay');
assert.equal(expansionState.replaySnapshot,null);assert.equal(expansionState.snap,snap);

const coverageHandlers={},coverageCanvas={scrollLeft:0,scrollTop:0,addEventListener(name,listener){coverageHandlers[name]=listener}};
let activeCanvas=coverageCanvas;
const panels=['findings','assets','coverage'].map(key=>({dataset:{researchPanel:key},hidden:key!=='findings',querySelectorAll:()=>[],querySelector:selector=>selector==='.graph-section .graph-shell'?activeCanvas:null}));
const scrollWorkbench={dataset:{researchRun:'scroll-regression'},querySelectorAll:selector=>selector==='[data-research-panel]'?panels:[],querySelector(selector){return selector==='[data-research-panel]:not([hidden])'?panels.find(panel=>!panel.hidden):panels.find(panel=>selector==='[data-research-panel="'+panel.dataset.researchPanel+'"]')}};
activateResearchTab(scrollWorkbench,'coverage');
coverageCanvas.scrollLeft=35;coverageCanvas.scrollTop=25;coverageHandlers.scroll();
activateResearchTab(scrollWorkbench,'findings',true);activateResearchTab(scrollWorkbench,'coverage',true);
assert.equal(coverageCanvas.scrollLeft,35);assert.equal(coverageCanvas.scrollTop,25);
coverageCanvas.scrollLeft=75;coverageCanvas.scrollTop=50;
activateResearchTab(scrollWorkbench,'coverage',true);
assert.equal(coverageCanvas.scrollLeft,75,'reselecting the active tab does not restore stale scroll');
assert.equal(coverageCanvas.scrollTop,50);
coverageHandlers.scroll();
activeCanvas={...coverageCanvas,scrollLeft:0,scrollTop:0};
activateResearchTab(scrollWorkbench,'coverage');
assert.equal(activeCanvas.scrollLeft,75,'a replacement canvas restores the latest scroll event');assert.equal(activeCanvas.scrollTop,50);
panels[2].hidden=true;activeCanvas.scrollLeft=0;activeCanvas.scrollTop=0;coverageHandlers.scroll();
activeCanvas={...coverageCanvas,scrollLeft:0,scrollTop:0};
activateResearchTab(scrollWorkbench,'coverage');
assert.equal(activeCanvas.scrollLeft,75,'hiding a canvas does not replace its saved viewport with zeros');assert.equal(activeCanvas.scrollTop,50);

const previousDocument=globalThis.document;
try{
  globalThis.document={querySelectorAll:()=>[{dataset:{explorationRun:'parent'}}]};
  assert.match(renderExplorationDetail(snap,'asset:host-a'),/data-command="expand"[^>]*data-current="true"/);
  const historicalDetail=renderExplorationDetail({...snap,history_sequence:17},'asset:host-a');
  assert.match(historicalDetail,/data-history-sequence="17"/);
  assert.match(historicalDetail,/data-command="expand"[^>]*data-current="false"/);
  let hidden=false;
  const handlers={},svg={dataset:{naturalWidth:'1000',naturalHeight:'700'},style:{},setAttribute(){}},zoom={};
  let canvas={dataset:{},style:{},clientWidth:420,clientHeight:180,scrollLeft:0,scrollTop:0,querySelector:()=>svg,addEventListener(name,listener){handlers[name]=listener}};
  const graphRoot={dataset:{explorationRun:'deferred-scroll-regression'},closest:()=>hidden?{}:null,querySelectorAll:()=>[],querySelector:selector=>['.graph-shell','.exploration-canvas'].includes(selector)?canvas:selector==='.exploration-zoom'?zoom:null};
  globalThis.document={querySelectorAll:()=>[graphRoot]};
  mountExploration();canvas.scrollLeft=70;canvas.scrollTop=35;handlers.scroll();
  hidden=true;mountExploration();canvas.scrollLeft=0;canvas.scrollTop=0;handlers.scroll();
  hidden=false;mountExploration();
  assert.equal(canvas.scrollLeft,70);assert.equal(canvas.scrollTop,35,'a retained canvas restores after a hidden reconciliation');
  hidden=true;canvas={...canvas,dataset:{},style:{},scrollLeft:0,scrollTop:0};
  mountExploration();
  assert.equal(canvas.dataset.panMounted,undefined,'a hidden canvas does not consume its first mount');
  hidden=false;mountExploration();
  assert.equal(canvas.dataset.panMounted,'true');
  assert.equal(canvas.scrollLeft,70);assert.equal(canvas.scrollTop,35,'first visible mount restores both saved axes');
}finally{if(previousDocument===undefined)delete globalThis.document;else globalThis.document=previousDocument}
assert.equal(JSON.stringify(s),before,'view switching and expansion leave the stored snapshot unchanged');
console.log('research workbench: source-pinned expansion, independent filters, deferred graph mounting and latest-scroll restoration PASS');
