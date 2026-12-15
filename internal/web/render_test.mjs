import {callLinks} from './static/conversation.js';
import {evidenceDetail} from './static/evidence.js';
import assert from 'node:assert/strict';
import {renderPage,pageInfo,resolveRoute} from './static/views.js';
import {assetGraph,explorationGraph} from './static/graphs.js';
import {explorationData,renderExplorationDetail} from './static/exploration.js';
import {readConfigForm} from './static/settings.js';
import {readTask,readMCP,pendingTools,recordDetail,budgetHelp,resultPanel,mcpDetail,mcpTools as serviceTools,mcpDescription} from './static/workforms.js';
import {sourceLinks,integrationActions,readIntegration,integrationResult} from './static/integrations.js';

const run={id:'run-1',goal:'<img src=x onerror=alert(1)>',status:'completed',usage:{},created_at:'2026-01-01T00:00:00Z'};
const evidence={id:'ev-1',call_id:'call-1',request_id:'request-1',type:'tool_execution',verification:'verified',content:'<script>bad()</script>'};
const snap={run,coverage:{total:1,verified:1,negative:0,uncovered:0,excluded:1},result:{status:'success',cleanup_status:'completed'},messages:[{id:'m1',role:'assistant',content:'hello',thinking:'inspect',tool_calls:[{name:'exec'}]}],actions:[{call_id:'call-1',request_id:'request-1',adapter:'exec',name:'exec',status:'completed',result:{artifacts:[{hash:'a'.repeat(64),kind:'stdout',bytes:100}]}}],evidence:[evidence],plan:{tasks:[{id:'task-1',goal:'verify',status:'verified',child_run_id:'child-1',evidence_ids:['ev-1'],evidence_run_id:'run-1'}],frontier:[]},workers:[{id:'w1',task_id:'task-1',run_id:'child-1',status:'completed',cleanup_status:'completed'}],assets:[{id:'a1',kind:'host',value:'localhost',coverage:'verified',evidence_ids:['ev-1']},{id:'a2',kind:'port',value:'80',coverage:'discovered',parent_id:'a1'}],relations:[{from:'a1',to:'a2',kind:'contains'}],events:[{sequence:1,type:'model_stream',summary:'delta',data:{delta:{kind:'text',text:'token'}}}],worker_messages:[]};
const tool=(adapter,name)=>({adapter,definition:{function:{name,description:'fixture'}}});
const state={selected:'run-1',runs:[run],snap,tools:[tool('builtin','read_skill'),tool('exec','exec'),tool('mcp','external')],skills:[],config:{provider:{},context:{}},settingTab:'provider',historyFilter:'',eventFilter:'',graphFilter:'',lastSeq:1};
for(const page of Object.keys(pageInfo)){
  const html=renderPage({...state,page});
  assert.ok(html.length>100,page);
  assert.ok(!html.includes('<img src=x'),`unescaped goal in ${page}`);
  assert.ok(!html.includes('<script>bad()'),`unescaped evidence in ${page}`);
}

// Task tab totals must bypass action rows, including zero and partial totals.
const tabReports=[{kind:'final',subject_id:'root'},{kind:'final',subject_id:'root'},{kind:'task',subject_id:'child'}];
const tabActions=[{result:{artifacts:[{kind:'stdout'},{kind:'file'},{kind:'stderr'},{kind:'file'}]}},{}];
for(const [totals,count,reads] of [
  [undefined,4,1],[null,4,1],[{},4,1],[{archives:99},4,1],
  [{reports:5},7,1],[{artifacts:null,reports:0},2,1],
  [{artifacts:0},2,0],[{artifacts:7},9,0],
  [{archives:0,artifacts:0,reports:0},0,0],
  [{archives:99,artifacts:3,reports:5},8,0],
]){
  let actionReads=0;
  const html=renderPage({...state,page:'history',taskTab:'result',snap:{...snap,reports:tabReports,totals,get actions(){
    assert.ok(reads,'task tabs must not read actions when artifacts total is present');
    actionReads++;return tabActions;
  }}});
  assert.equal(html.match(/id="task-tab-artifacts"[^>]*>报告与文件<span class="tab-count">(\d+)<\/span><\/button>/)?.[1],String(count),JSON.stringify(totals));
  assert.equal(actionReads,reads);
}

// An explicit inactive execution changes only presentation, never durable run state.
for(const recorded of ['running','waiting_tool']){
  for(const execution of [false,true,undefined]){
    const current=Object.freeze({...run,status:recorded,...(execution===undefined?{}:{execution_active:execution})});
    const detail=renderPage({...state,page:'history',snap:{...snap,run:current}});
    const heading=detail.slice(detail.indexOf('class="task-title-row"'),detail.indexOf('class="task-context"'));
    if(execution===false){
      assert.match(heading,/class="status dormant"/);assert.match(heading,/当前未执行，可恢复/);
      assert.match(heading,/data-action="resume"[^>]*>恢复运行/);
    }else{
      assert.doesNotMatch(heading,/status dormant/);assert.match(heading,new RegExp('class="status '+recorded+'"'));
      assert.match(heading,/data-action="resume"[^>]*disabled/);
    }
    assert.equal(current.status,recorded);
  }
}

const history=renderPage({...state,page:'history'});
assert.match(history,/data-message="m1"/);
assert.match(history,/id="message-kind"/);
assert.match(history,/data-action="branch"/);
const assets=renderPage({...state,page:'assets'});
assert.match(assets,/id="asset-source"/);
assert.match(assets,/value="included"/);
assert.match(assets,/排除 1 项/);
const graph=explorationGraph(state);
for(const id of ['child-1','task-1'])assert.ok(renderExplorationDetail(snap,'task:task-1').includes(id),'settled task detail retains '+id);
assert.doesNotMatch(graph,/data-id="task:task-1"/,'settled directions fold behind the default current task view');
const graphEvidence=explorationData(snap).nodes.find(n=>n.id==='evidence:ev-1');
assert.equal(graphEvidence.record.call_id,'call-1','folded evidence keeps its original call identity');
assert.match(renderExplorationDetail(snap,graphEvidence.id),/call-1/);
const filtered=assetGraph({...state,graphFilter:'verified'});
assert.ok(filtered.includes('localhost'));
assert.ok(filtered.includes('data-id="a2"'),'highlighting preserves upstream/downstream nodes');
assert.ok(filtered.includes('class="edge"'),'highlighting preserves actual relationships');
assert.match(filtered,/coverage-muted/);
assert.match(assets,/role="tablist" aria-label="发现与探索视图"/);
assert.match(assets,/aria-controls="research-panel-findings" aria-selected="true" tabindex="0" data-research-tab="findings"/,'task view opens to the findings table');
assert.match(assets,/data-research-panel="assets" hidden/);
assert.match(assets,/data-research-panel="exploration" hidden/);
assert.match(assets,/data-research-panel="coverage" hidden/);
assert.ok(assets.indexOf('资产与关系')<assets.indexOf('data-research-catalog="assets"'),'asset and relation registration stays at the asset view entry');
const settings=renderPage({...state,page:'settings',settingTab:'tools'});
assert.match(settings,/MCP 服务/);
assert.doesNotMatch(settings,/role="tablist"/);
assert.doesNotMatch(settings,/data-action="tool-detail"/);
assert.match(settings,/<details id="run-tool-selection" class="config-section">/);
assert.match(settings,/<details id="advanced-tool-config">/);
assert.doesNotMatch(settings,/内置运行能力/);
assert.doesNotMatch(settings,/data-action="tool-detail" data-index="0"/);
const mcpTools=Array.from({length:25},(_,i)=>({...tool('mcp',`browser_${i}`),server_name:'browser'}));
const mcpState={...state,tools:[...mcpTools,tool('local','command')],config:{...state.config,mcp:[{name:'browser',command:'node'}]}};
const mcpHome=renderPage({...mcpState,page:'overview'});
assert.match(mcpHome,/<strong>1<\/strong><span>MCP 接入<\/span>/);
assert.doesNotMatch(mcpHome,/25/);
assert.match(renderPage({...mcpState,page:'settings',settingTab:'tools'}),/25 个工具接口/);
assert.match(settings,/id="tool-selection-form"/);
assert.match(settings,/data-tool-id="external"/);
const selected=renderPage({...state,page:'settings',settingTab:'tools',snap:{...snap,run:{...run,tool_selection:{ids:['external']}}}});
assert.match(selected,/data-tool-id="external" checked/);
const paused=renderPage({...state,page:'history',snap:{...snap,run:{...run,status:'paused'}}});
assert.match(paused,/value="steer">调整当前运行（入队）/);
const fields={'provider-url':'http://127.0.0.1:9876/v1','provider-model':'fixture-model','provider-key':'[stored secret]','prompt-path':'','context-window':'250000','model-window':'0','context-reserve':'16384','compaction-mode':'semantic'};
globalThis.document={getElementById:id=>Object.hasOwn(fields,id)?{value:fields[id]}:null};
const submitted=readConfigForm(state.config,'provider');
assert.equal(submitted.provider.url,fields['provider-url']);
assert.equal(submitted.provider.model,fields['provider-model']);
const saved=renderPage({...state,page:'settings',config:submitted});
assert.match(saved,/value="http:\/\/127.0.0.1:9876\/v1"/);
assert.match(saved,/value="fixture-model"/);
delete globalThis.document;
for(const page of ['planner','assets','events'])assert.match(renderPage({...state,page,snap:null}),/先选择一个运行/);
assert.match(renderPage({...state,page:'evidence',snap:null,chains:[]}),/暂无操作证据链/);
console.log('Web render checks passed: 7 pages, escaped data, lineage, filters, empty states, directory separation.');

// User-facing commands retain the actual protocol and persisted identities.
assert.doesNotMatch(paused, /value="message"/);
assert.equal((history.match(/value="message"/g)||[]).length,1);
assert.match(history,/data-action="continue"/);
assert.match(settings,/id="tool-filter"/);
assert.match(settings,/data-tool-search=/);
assert.doesNotMatch(settings,/id="mcp-form"/);
assert.match(settings,/data-action="mcp-new"/);
assert.match(renderPage({...state,page:'planner'}),/id="task-form"/);
const output=renderPage({...state,page:'events',eventsRaw:true,snap:{...snap,events:[{sequence:2,type:'tool_output',data:{stream:'stdout',content:'ACTUAL_STDOUT_MARKER'}}]}});
assert.match(output,/ACTUAL_STDOUT_MARKER/);
const waiting={...snap,run:{...run,status:'waiting_tool'},messages:[{role:'assistant',tool_calls:[{id:'missing-call',name:'missing_tool',arguments:'{}'}]}]};
assert.match(pendingTools(waiting,state.tools),/trace tool run-1 missing-call/);
assert.doesNotMatch(pendingTools(waiting,[tool('mcp','missing_tool')]),/trace tool run-1 missing-call/);
assert.match(recordDetail('asset-detail',{id:'a',value:'host',source_run_id:'child-2'},snap),/data-id="child-2"/);
const taskValues={'task-id':'second','task-goal':'Verify result','task-mode':'explore','task-priority':'3','task-predicate':'OK'};
const form={querySelector:selector=>({value:taskValues[selector.slice(1)]}),querySelectorAll:selector=>selector==='[data-task-input]:checked'?[{dataset:{taskInput:'input-1'}}]:[{dataset:{dependency:'task-1'}}]};
const tasks=readTask(form,snap.plan.tasks);
assert.equal(tasks[0],snap.plan.tasks[0]);
assert.deepEqual(tasks[1],{id:'second',goal:'Verify result',completion_criteria:'',mode:'explore',priority:3,success_contains:'OK',input_attachment_ids:['input-1'],dependencies:['task-1']});
const mcpValues={'mcp-original':JSON.stringify({name:'browser',command:'old'}),'mcp-name':'browser','mcp-description':'Local analysis','mcp-transport':'stdio','mcp-command':'node','mcp-args':JSON.stringify(['C:\\Program Files\\server.js','--stdio']),'mcp-dir':'','mcp-env':'TOKEN=[stored secret]\nPAIR=a=b'};
const next=readMCP({querySelector:selector=>({value:mcpValues[selector.slice(1)],checked:false})},{mcp:[{name:'other',command:'python'},{name:'browser',command:'old'}]});
assert.equal(next.mcp.length,2);
assert.deepEqual(next.mcp[1].args,['C:\\Program Files\\server.js','--stdio']);
assert.deepEqual(next.mcp[1].env,{TOKEN:'[stored secret]',PAIR:'a=b'});
assert.equal(next.mcp[1].disabled,true);
assert.equal(next.mcp[1].description,'Local analysis');
assert.equal(mcpDescription({name:'custom',description:'Configured description'}),'Configured description');
const service=mcpDetail(mcpState.config,mcpState.tools,0);
assert.match(service,/启动本地程序/);
assert.match(service,/查看工具（25）/);
assert.doesNotMatch(service,/data-action="tool-detail"/);
const serviceCatalog=serviceTools(mcpState.config,[...mcpState.tools,{...tool('mcp','unrelated'),server_name:'other'}],0);
assert.match(serviceCatalog,/data-action="tool-detail"/);
assert.doesNotMatch(serviceCatalog,/unrelated/);
const disabledConfig={...mcpState.config,mcp:[{...mcpState.config.mcp[0],disabled:true}]};
assert.match(mcpDetail(disabledConfig,[],0),/已禁用 · 配置保留，目录未加载/);
assert.doesNotMatch(mcpDetail(disabledConfig,[],0),/0 个工具接口/);
console.log('Desktop UX checks passed: state-aware continue, actual stdout, missing-tool instructions, forms and provenance.');

const reviewed={...snap,result:{status:'incomplete',summary:'Result summary',terminal_reason:'cleanup pending',cleanup_status:'unknown',answers:[{kind:'answer',value:'<b>answer</b>',verified:false,evidence_ids:['ev-1']}],evidence_ids:['ev-1'],reproduction_steps:['Run command','Check output']}};
const results=renderPage({...state,page:'history',taskTab:'result',snap:reviewed});
assert.match(results,/cleanup pending/);
assert.match(results,/&lt;b&gt;answer&lt;\/b&gt;/);
assert.match(results,/尚无清理验证结论/);
assert.match(results,/Run command/);
assert.match(renderPage({...state,page:'history'}),/RUN BUDGET/);
assert.match(renderPage({...state,page:'events',eventsRaw:true,eventFilter:'absent-type'}),/本页没有匹配事件/,'an absent explicit type remains an empty filter, never silently shows other events');
assert.match(renderPage({...state,page:'events',eventsRaw:true,eventFilter:'model_stream'}),/1 条记录/,'an existing raw type returns the exact matching event');
assert.match(renderPage({...state,page:'events',eventHistory:{events:[{sequence:2,type:'run_failed',summary:'失败保留'}]}}),/失败保留/,'summary mode retains failure events');
assert.match(renderPage({...state,page:'events',eventsRaw:true,eventQuery:'no match'}),/0 条记录/);
assert.match(renderPage({...state,catalogMode:'records',page:'history',taskTab:'evidence',evidenceQuery:'no match'}),/没有匹配证据/);
assert.match(renderPage({...state,page:'history',historyDetail:false,historyStatus:'failed'}),/会话 0 \/ 1/);
assert.match(renderPage({...state,page:'settings',config:null,settingsError:'config offline'}),/data-action="reload-settings"/);
assert.doesNotMatch(renderPage({...state,page:'events'}),/id="event-1"/,'summary mode hides raw token frames');
assert.match(renderPage({...state,page:'events',eventsRaw:true}),/id="event-1"/);
assert.doesNotMatch(graph,/data-exploration-search="evidence:ev-1/,'evidence details fold behind the default task mainline');
assert.match(renderPage({...state,page:'assets',snap:null}),/href="#overview"/);
const workerPlanner=renderPage({...state,page:'planner'});
assert.match(workerPlanner,/id="worker-form-w1"/);
assert.match(workerPlanner,/暂停的 Worker 可保留消息等待恢复/);
assert.match(workerPlanner,/data-action="worker-cancel" data-worker="w1" disabled/);
const workerWorkspace=renderPage({...state,page:'history'});
assert.match(workerWorkspace,/只读快照/);
assert.match(workerWorkspace,/data-action="worker-refresh"/);
assert.match(pendingTools({...waiting,run:{...run,status:'paused'},actions:[{call_id:'missing-call',status:'uncertain'}]},[tool('mcp','missing_tool')]),/执行状态或部分操作结果尚待核对/);
assert.match(renderPage({...state,page:'history',historyDetail:false}),/id="history-filter" data-ephemeral="true"/);
assert.match(assets,/id="graph-filter" data-ephemeral="true"/);
console.log('Result, budget, search, recovery and record identity checks passed.');
assert.match(budgetHelp(run),/id="budget-form"/);
assert.doesNotMatch(budgetHelp(run),/trace resume/);
assert.match(budgetHelp({...run,status:'paused'}),/name="max_actions"/);
assert.match(budgetHelp({...run,status:'running'}),/先暂停当前运行/);
assert.deepEqual(resolveRoute('#mcp'),{page:'settings',settingTab:'tools'});
assert.deepEqual(resolveRoute('#models'),{page:'settings',settingTab:'provider'});
assert.deepEqual(resolveRoute('#skills'),{page:'settings',settingTab:'skills'});
assert.deepEqual(resolveRoute('#settings'),{page:'settings',settingTab:'provider'});
const linked=callLinks(snap.actions[0],snap);
assert.match(linked,/data-action="evidence-detail"/);
assert.match(linked,/data-action="artifact"/);
assert.match(linked,/download>下载产物/);
const claim=resultPanel({...snap,result:{status:'incomplete',summary:JSON.stringify({trace_result:{status:'success',summary:'Readable claim',answers:[{value:'not verified'}]}}),terminal_reason:'planned tasks remain unresolved',cleanup_status:'unknown'}});
assert.match(claim,/Readable claim/);
assert.match(claim,/计划中仍有任务未完成/);
assert.match(claim,/status incomplete/);
assert.doesNotMatch(claim,/not verified/);
// The catalog route must detach task ownership, and archive entries must
// point at the clicked run rather than the most recently selected session.
assert.deepEqual(resolveRoute('#overview',run.id),{page:'overview',historyDetail:false});
for(const [hash,mode] of [['#evidence','chains'],['#evidence/records','records']]){
  const route=resolveRoute(hash,run.id);
  assert.deepEqual(route,{page:'evidence',historyDetail:false,catalogMode:mode});
  const html=renderPage({...state,...route,chains:[],catalog:[]});
  assert.ok(html.includes(`href="${hash}" aria-current="page"`));
  assert.doesNotMatch(html,/id="task-tab-evidence"|id="run-selector"/);
}
{
  const visible={...run,id:'source A'},hidden={...run,id:'hidden',deleted:true};
  const archive={...state,page:'history',historyDetail:false,runs:[visible],hiddenRuns:[hidden]};
  const html=renderPage(archive);
  assert.match(html,/class="session-evidence" href="#history\/source%20A\?tab=evidence"/);
  assert.doesNotMatch(renderPage({...archive,historyHidden:true}),/session-evidence/);
  const target=resolveRoute('#history/source%20A?tab=evidence');
  assert.equal(target.runID,visible.id);assert.equal(target.deepLink.tab,'evidence');
}
const archivePage=renderPage({...state,page:'history',taskTab:'evidence'});
assert.match(archivePage,/data-action="task-tab" data-tab="artifacts"/);
assert.doesNotMatch(archivePage,/id="record-panel-artifacts"/,'inactive artifact cards are not generated');
assert.doesNotMatch(renderPage({...state,page:'history',taskTab:'artifacts'}),/id="record-panel-evidence"/,'inactive evidence cards are not generated');
assert.match(evidenceDetail(evidence,snap),/data-action="artifact"/);
assert.doesNotMatch(archivePage,/id="artifact-records"/,'artifact anchor belongs to the artifact tab');
assert.match(renderPage({...state,page:'history',taskTab:'artifacts'}),/id="artifact-records" tabindex="-1"/);
assert.match(archivePage,/id="evidence-records" tabindex="-1"/);
const skillsPage=renderPage({...state,page:'settings',settingTab:'skills'});
assert.ok(skillsPage.indexOf('id="skill-filter"')<skillsPage.indexOf('id="skill-root-config"'));
assert.match(skillsPage,/<details id="skill-root-config" class="section-gap">/);

const github='https://github.com/MG1937/ASC',localPath='E:\\cli\\_refs\\ASC';
const sources=sourceLinks({github_url:github,local_path:localPath});
assert.match(sources,/href="https:\/\/github.com\/MG1937\/ASC"/);
assert.ok(sources.includes(localPath));
assert.match(sources,/data-action="copy-path"/);
const skillFile=localPath+'\\SKILL.md',skillSources=sourceLinks({path:skillFile,local_path:localPath,github_url:github});
assert.match(skillSources,/Skill 文件/);
assert.match(skillSources,/项目目录/);
assert.ok(skillSources.includes(skillFile));
assert.doesNotMatch(sourceLinks({path:localPath}),/GitHub|href=/);
assert.doesNotMatch(sourceLinks({url:'http://localhost:8080/mcp'}),/本地路径/);
assert.doesNotMatch(sourceLinks({github_url:'javascript:alert(1)'}),/href=/);
assert.doesNotMatch(sourceLinks({path:'<img src=x>'}),/<img/);
assert.match(integrationActions({github_url:github,update_source:'git'},'skill','droid-asc'),/data-kind="skill" data-name="droid-asc"/);
assert.match(integrationActions({github_url:github,integration_id:'project-1'},'mcp','custom'),/data-id="project-1"/);
assert.equal(integrationActions({path:localPath},'skill','local'),'');
const homepageMCP={name:'homepage-only',url:'https://example.invalid/mcp',github_url:github};
assert.equal(integrationActions(homepageMCP,'mcp',homepageMCP.name),'');
assert.match(sourceLinks(homepageMCP,'mcp'),/项目主页/);
assert.match(sourceLinks(homepageMCP,'mcp'),/href="https:\/\/github.com/);
assert.match(integrationActions({...homepageMCP,local_path:localPath},'mcp',homepageMCP.name),/integration-check/);
assert.match(integrationActions({...homepageMCP,integration_id:'saved-project'},'mcp',homepageMCP.name),/data-id="saved-project"/);
const formValues={'integration-url':'https://github.com/example/repo/tree/main/mcp','integration-name':'custom','integration-command':'node','integration-args':'C:\\Program Files\\server.js\n--stdio','integration-env':'TOKEN=a=b\nEMPTY='};
const importForm={dataset:{kind:'mcp'},querySelector:selector=>({value:formValues[selector.slice(1)]})};
assert.deepEqual(readIntegration(importForm),{kind:'mcp',url:formValues['integration-url'],name:'custom',disabled:false,mcp:{name:'custom',disabled:false,command:'node',args:['C:\\Program Files\\server.js','--stdio'],env:{TOKEN:'a=b',EMPTY:''}}});
formValues['integration-command']='';
assert.throws(()=>readIntegration(importForm),/同时填写启动命令/);
formValues['integration-args']='';formValues['integration-env']='';
assert.equal(readIntegration(importForm).mcp,undefined);
assert.equal(readIntegration({...importForm,querySelector:selector=>selector==='#integration-enabled'?{checked:false}:importForm.querySelector(selector)}).disabled,true);
formValues['integration-command']='node';formValues['integration-env']='INVALID';
assert.throws(()=>readIntegration(importForm),/名称=值/);
assert.match(integrationResult({status:'local_changes'}),/已保留当前版本/);
assert.match(integrationResult({status:'pinned'}),/已固定版本，不跟踪分支更新/);
assert.match(integrationResult({status:'imported',integration:{mcp_names:['new']},config:{mcp:[{name:'new',disabled:true}]}}),/服务尚未启动/);
assert.match(integrationResult({status:'update_available',latest_revision:'1234567890123456'}),/立即更新.*123456789012/);
const sourceSkills=renderPage({...state,page:'settings',settingTab:'skills',skills:[{name:'droid-asc',description:'Android analysis',path:localPath,github_url:github,update_source:'git'}]});
assert.ok(sourceSkills.indexOf('class="skill-row"')<sourceSkills.indexOf('id="github-import"'));
assert.match(sourceSkills,/data-action="integration-check"/);
const sourceMCP=mcpDetail({mcp:[{name:'custom',command:'node',github_url:github,local_path:localPath}]},[],0);
assert.match(sourceMCP,/href="https:\/\/github.com\/MG1937\/ASC"/);
assert.match(sourceMCP,/data-action="mcp-tools"/);
const localTools=renderPage({...state,page:'settings',settingTab:'local',config:{...state.config,local_tools:[{name:'droidasc',command:'python',github_url:github,local_path:localPath},{name:'lightpanda',command:'python',github_url:'https://github.com/lightpanda-io/browser'},{name:'cloakbrowser',command:'python',github_url:'https://github.com/CloakHQ/CloakBrowser'}]}});
assert.match(localTools,/class="mcp-service" data-integration-kind="local"/);
assert.equal((localTools.match(/data-integration-kind="local"/g)||[]).length,2);
assert.match(localTools,/浏览器扩展/);
assert.doesNotMatch(localTools,/>droidasc<|data-tool-id="local_droidasc"|href="#local-tools"/);
assert.match(localTools,/data-action="local-detail" data-index="0"/);
assert.match(localTools,/data-action="local-tools" data-index="0"/);
console.log('Integration checks passed: GitHub/local provenance, import arguments, update feedback and directory separation.');
