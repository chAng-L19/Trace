import assert from 'node:assert/strict';
import {artifactsPanel,finalReportStatus} from './static/workspace.js';
import {resultPanel} from './static/workforms.js';
import {renderPage} from './static/views.js';

const report={id:'version-1',kind:'final',subject_id:'result',version:1,source_digest:'source-hash',translation_status:'complete',source_status:'current',files:[{name:'summary.zh-CN.md',hash:'zh'},{name:'summary.en.md',hash:'en'}]};
const snap={run:{id:'run'},reports:[report],actions:[{name:'exec',call_id:'call',request_id:'request',result:{artifacts:[{kind:'stdout',name:'RAW_STDOUT',hash:'stdout',bytes:100},{kind:'stderr',name:'RAW_STDERR',hash:'stderr',bytes:100},{kind:'search_response',name:'RAW_SEARCH',hash:'search',bytes:100},{kind:'file',name:'actual-file.txt',hash:'file',bytes:50}]}}]};
const html=artifactsPanel(snap);
assert.match(html,/总结报告/);
assert.match(html,/actual-file.txt/);
assert.match(html,/report_id=version-1&amp;language=en/);
assert.match(html,/report_id=version-1&amp;language=zh-CN/);
assert.doesNotMatch(html,/RAW_STDOUT|RAW_STDERR|RAW_SEARCH/);
assert.doesNotMatch(html,/\/api\/artifacts\/(stdout|stderr|search)\/download/);
assert.match(html,/<details class="section-gap"><summary>内部工具记录/);
const pending=artifactsPanel({...snap,reports:[report,{...report,id:'version-2',version:2,translation_status:'translation_missing',missing_languages:['en'],source_status:'changed'}]});
assert.match(pending,/缺少实质译文：en/);
assert.match(pending,/历史报告版本/);
assert.match(pending,/来源版本 已变化/);
const result=resultPanel({...snap,result:{status:'failed',cleanup_status:'unknown',summary:'原始业务失败，译文仍待补齐。'}});
assert.match(result,/data-language="en"/);
assert.match(result,/data-language="zh-CN"/);
assert.match(result,/原始业务失败/);
const state={page:'history',selected:'run',historyDetail:true,taskTab:'artifacts',runs:[],tools:[],snap:{...snap,run:{...snap.run,goal:'报告计数',status:'completed'},messages:[],plan:{tasks:[]}}};
const reportView=(run,reports=[],extra={})=>renderPage({...state,snap:{...state.snap,run:{...state.snap.run,...run},reports,...extra}});
assert.match(reportView({status:'waiting_tool'}),/最终总结：运行尚未结束 · 未见最终归档/);
assert.match(reportView({status:'running',pause_reason:'child_report_delivery_pending'}),/最终总结：等待子报告/);
assert.match(reportView({status:'running'},[],{report_delivery:{pending:true}}),/最终总结：报告交付待处理 · 等待补交/);
assert.match(reportView({},[{...report,translation_status:'translation_missing'}]),/最终总结：当前版本有归档回执 · 待补译/);
assert.match(reportView({},[{...report,source_status:'changed'}]),/最终总结：仅有历史版本/);
const noFile=reportView({},[{...report,files:[]}],{result:{status:'success'}});
assert.match(noFile,/最终总结：报告 CAS 文件缺失或不可读 · 需显式修复/);
assert.match(noFile,/最终总结 · result · v1/,'missing CAS bytes retain the archived receipt');
assert.doesNotMatch(noFile,/report_id=version-1&amp;language=/,'missing CAS bytes never produce a download link');
assert.match(reportView({},[report],{result:{status:'failed',cleanup_status:'unknown'}}),/最终总结：当前版本有归档回执/);
assert.match(renderPage(state),/报告与文件 · 2/,'one report subject and one real file; no output archives');
assert.match(renderPage({...state,snap:{...state.snap,reports:[report,{...report,id:'new',version:2}]}}),/报告与文件 · 2/,'historical versions do not inflate the report count');
assert.match(renderPage({...state,snap:{...state.snap,totals:{reports:20,artifacts:4}}}),/报告与文件 · 24/,'bounded activity uses complete report and file counts');

for(const [pause_reason,reason] of [['report_delivery_error','补交失败'],['report_delivery_no_progress','补交无进展']]){
  for(const status of ['success','incomplete','failed']){
    const error='report follow-up error <script>fixture</script>';
    const paused={...state.snap,run:{...state.snap.run,status:'paused',pause_reason},reports:[],report_delivery:{pending:true,error},result:{status,summary:'业务结果保留'}};
    const before=JSON.stringify(paused);
    const artifactView=renderPage({...state,snap:paused});
    const activityView=renderPage({...state,taskTab:'activity',snap:paused});
    for(const html of [artifactView,activityView]){
      assert.ok(html.includes('报告交付待处理 · '+reason));
      assert.ok(html.includes('交付错误：report follow-up error &lt;script&gt;fixture&lt;/script&gt;'));
      assert.ok(!html.includes('<script>fixture</script>'));
      assert.match(html,/data-action="resume"[^>]*>恢复运行/,'the existing resume action remains available');
      if(status==='success')assert.match(html,/业务结果：成功/,'delivery pause preserves business success');
    }
    assert.equal(JSON.stringify(paused),before,'rendering does not change business or delivery state');
  }
}
const childPending={...state.snap,run:{...state.snap.run,status:'paused',parent_run_id:'parent',parent_task_id:'task',pause_reason:'report_delivery_error'},reports:[],report_delivery:{pending:true,error:'child report error'},result:{status:'success'}};
assert.match(renderPage({...state,taskTab:'activity',snap:childPending}),/父运行通过 worker_resume 显式继续报告交付/);
for(const reports of [[],[{...report,translation_status:'translation_missing',missing_languages:['en'],files:report.files.slice(0,1)}]]){
  const requested={...state.snap,run:{...state.snap.run,report_policy:'on_request'},reports,result:{status:'success'}};
  const html=renderPage({...state,snap:requested});
  assert.match(html,/按需/);
  assert.doesNotMatch(html,/双语报告交付尚未完成|缺少实质译文|待补译|未见最终归档|文件未归档/,'internal on-request runs have no default bilingual obligation');
  assert.doesNotMatch(finalReportStatus(requested),/交付待处理/);
}
const explicitRequest={...childPending,run:{...childPending.run,report_policy:'on_request'}};
assert.match(renderPage({...state,snap:explicitRequest}),/报告交付待处理/,'an explicitly pending on-request report remains actionable');
for(const files of [[],report.files.slice(0,1)]){
  const missing={...state.snap,reports:[{...report,files}],result:{status:'success'}};
  const html=renderPage({...state,snap:missing});
  assert.match(html,/报告 CAS 文件缺失或不可读/);
  assert.match(html,/需显式修复/);
  assert.match(html,/读取与下载不会自动修复/);
  assert.doesNotMatch(html,/report_id=version-1&amp;language=en/,'the missing English CAS object has no link');
  assert.equal(missing.result.status,'success');
}
const unchecked={...state.snap,projection:'planner',reports:[{...report,source_status:'not_checked',files:[]}]};
assert.doesNotMatch(artifactsPanel(unchecked),/报告 CAS 文件缺失或不可读/,'unchecked projections do not prove CAS loss');
console.log('U7 report UI: bilingual files, immutable versions, explicit missing translation and internal source output separation passed.');
