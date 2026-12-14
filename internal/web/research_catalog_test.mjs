import assert from 'node:assert/strict';
import {researchHeader,researchFindings,researchAssetCatalog,matchesResearchRow,filterResearchCatalog,mountResearchCatalog} from './static/research-catalog.js';

const snap={run:{id:'parent',status:'paused'},assets:[
  {id:'host-a',kind:'host',value:'<script>asset</script>',coverage:'uncertain',scope:'excluded',source_run_id:'child',source_task_id:'task-a',evidence_ids:['shared','parent/owned']},
  {id:'file-b',kind:'file',value:'fixture.txt',coverage:'observed',parent_id:'host-a',evidence_ids:['shared']},
],relations:[{from:'host-a',to:'file-b',kind:'contains'}],findings:[
  {id:'finding-a',title:'<img src=x>',severity:'high',status:'reviewed',source_status:'unknown',triage:'fixed',impact:'shared observation',root_cause:'inconsistent mapping',evidence_ids:['shared'],references:[{id:'shared',hash:'fixed'}]},
  {id:'finding-b',title:'second record',severity:'info',status:'needs_evidence',triage:'open',impact:'unconfirmed'},
]};
const s={snap,selected:'parent'},before=JSON.stringify(s);
const assets=researchAssetCatalog(s),findings=researchFindings(s),header=researchHeader(s);
assert.match(header,/登记发现/);
assert.match(assets,/data-research-catalog="assets"/);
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
mountResearchCatalog({querySelectorAll(){return [root]}});
assert.deepEqual(rows.map(row=>row.hidden),[true,false]);
console.log('research catalogs: scope, exact provenance, filters, escaping and presentation-only state PASS');
