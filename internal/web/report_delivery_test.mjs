import assert from 'node:assert/strict';
import {test} from 'node:test';
import {createHash} from 'node:crypto';
import {createDelivery,reportDownloads} from './static/delivery.js';
import {renderExplorationDetail} from './static/exploration.js';
import {artifactsPanel} from './static/workspace.js';

const report={id:'final-v1',kind:'final',subject_id:'result',version:1,source_status:'current',translation_status:'complete',files:[{name:'report.zh-CN.md'},{name:'report.en.md'}]};
const snap=(reports=[report],id='run-A')=>({run:{id},reports,result:{summary:'Recorded result'}});
const digest=value=>createHash('sha256').update(value).digest('hex');
function button(html,language){
  const tag=html.match(/<button\b[^>]*>/g)?.find(t=>t.includes('data-language="'+language+'"'));
  if(!tag)return;
  const attr=name=>tag.match(new RegExp('data-'+name+'="([^"]*)"'))?.[1];
  return {dataset:{format:attr('format'),run:attr('run'),reportId:attr('report-id'),language:attr('language')}};
}
function repairButton(html){
  const tag=html.match(/<button\b[^>]*>/g)?.find(t=>t.includes('data-action="report-repair"'));
  return tag?{dataset:{run:tag.match(/data-run="([^"]*)"/)?.[1]}}:undefined;
}
function fixture(t){
  const state={selected:'run-A',snap:snap()},urls=[],saved=[],blobs=[],notes=[],graphRoots=[],refreshes=[],navigation={value:0};
  const bytes={'final-v1':'version one archived bytes','final-v2':'version two different bytes'};
  const fetchCall=t.mock.method(globalThis,'fetch',async url=>{
    urls.push(url);const id=new URL(url,'http://fixture').searchParams.get('report_id');
    return new Response(bytes[id]||'other export');
  });
  t.mock.method(URL,'createObjectURL',blob=>{blobs.push(blob);return 'blob:fixture'});
  t.mock.method(URL,'revokeObjectURL',()=>{});
  globalThis.document={body:{append(){}},createElement(){return {click(){saved.push(this.download)},remove(){}}},querySelectorAll(selector){assert.equal(selector,'.exploration-view');return graphRoots}};
  t.after(()=>{delete globalThis.document});
  const refreshRun=t.mock.fn(async run=>{refreshes.push(run)});
  const {dispatch}=createDelivery({state,token:()=>({nav:navigation.value}),notice:text=>notes.push(text),refreshRun});
  return {state,urls,saved,blobs,notes,bytes,fetchCall,graphRoots,refreshes,refreshRun,navigation,dispatch,click:el=>dispatch('export',el)};
}
test('rendered report buttons fetch the selected Run, immutable version and language',async t=>{
  const f=fixture(t),other={...report,id:'stage-new',kind:'stage'};
  f.state.snap=snap([report,{...report,id:'final-v2',version:2},other]);
  for(const lang of ['zh-CN','en']){
    const html=lang==='en'?renderExplorationDetail(f.state.snap,'report'):reportDownloads(f.state.snap);
    await f.click(button(html,lang));
    assert.equal(f.urls.at(-1),'/api/runs/run-A/export?format=report&report_id=final-v2&language='+lang);
    assert.equal(digest(await f.blobs.at(-1).text()),digest(f.bytes['final-v2']));
  }
  assert.equal(f.saved.length,2);
  for(const format of ['json','evidence'])await f.click({dataset:{format}});
  assert.deepEqual(f.urls.slice(2),['/api/runs/run-A/export?format=json','/api/runs/run-A/export?format=evidence']);
});
test('report detail offers association expansion only for a mounted graph of the same Run',t=>{
  const f=fixture(t);
  for(const mountedRuns of [[],['run-B'],['run-B','run-A']]){
    f.graphRoots.splice(0,f.graphRoots.length,...mountedRuns.map(run=>({dataset:{explorationRun:run}})));
    const html=renderExplorationDetail(f.state.snap,'report');
    if(mountedRuns.includes('run-A'))assert.match(html,/data-command="expand" data-run="run-A" data-id="report"/);
    else assert.doesNotMatch(html,/data-command="expand"/);
    assert.deepEqual(button(html,'en').dataset,{format:'report',run:'run-A',reportId:'final-v1',language:'en'});
  }
  assert.deepEqual(f.urls,[]);assert.deepEqual(f.saved,[]);
});
test('a displayed v1 stays downloadable after v2 replaces the current projection',async t=>{
  const f=fixture(t),old=button(reportDownloads(f.state.snap),'en');
  f.state.snap=snap([{...report,id:'final-v2',version:2}]);
  await f.click(old);
  assert.equal(f.urls[0],'/api/runs/run-A/export?format=report&report_id=final-v1&language=en');
  assert.equal(digest(await f.blobs[0].text()),digest(f.bytes['final-v1']));
  assert.notEqual(digest(await f.blobs[0].text()),digest(f.bytes['final-v2']));
  assert.equal(f.saved.length,1);
});
test('missing archive or language renders no download; cross-Run and unbound clicks send nothing',async t=>{
  const f=fixture(t),old=button(reportDownloads(f.state.snap),'en');
  for(const [reports,status] of [[[],'报告未归档'],[[{...report,files:[]}],'报告 CAS 文件缺失或不可读'],[[{...report,source_status:'changed'}],'仅有历史归档'],[[{...report,source_status:'not_checked'}],'归档状态待核对']]){
    const html=reportDownloads(snap(reports));
    assert.ok(html.includes(status));assert.equal(button(html,'en'),undefined);
  }
  f.state.snap=snap([report],'run-B');await f.click(old);
  f.state.selected='run-B';await f.click(old);
  await f.click({dataset:{format:'report'}});
  assert.deepEqual(f.urls,[]);assert.deepEqual(f.saved,[]);
  const graph=renderExplorationDetail(snap([{...report,kind:'stage'}]),'report');
  assert.match(graph,/最终报告未归档/);assert.doesNotMatch(graph,/data-format="report"/);
  for(const missing of ['en','zh-CN']){
    const partial=snap([{...report,files:report.files.filter(f=>!f.name.endsWith('.'+missing+'.md'))}]);
    assert.equal(button(reportDownloads(partial),missing),undefined);
    const card=artifactsPanel(partial);
    assert.match(card,/生成时：中英文均已生成/);
    assert.ok(card.includes((missing==='en'?'English':'中文')+' 文件当前不可下载'));
    assert.ok(!card.includes('&amp;language='+missing+'"'));
  }
});
test('Run changes cancel a pending download while a newer report leaves fixed bytes intact',async t=>{
  const f=fixture(t);
  for(const crossRun of [true,false]){
    f.state.selected='run-A';f.state.snap=snap();
    const started=Promise.withResolvers(),body=Promise.withResolvers();
    f.fetchCall.mock.mockImplementation(async url=>{f.urls.push(url);return {ok:true,headers:new Headers(),blob:()=>{started.resolve();return body.promise}}});
    const sending=f.click(button(reportDownloads(f.state.snap),'en'));
    await started.promise;
    if(crossRun){f.state.selected='run-B';f.state.snap=snap([report],'run-B')}
    else f.state.snap=snap([{...report,id:'final-v2',version:2}]);
    body.resolve(new Blob([f.bytes['final-v1']]));await sending;
  }
  assert.deepEqual(f.urls,Array(2).fill('/api/runs/run-A/export?format=report&report_id=final-v1&language=en'));
  assert.equal(f.saved.length,1);
  assert.equal(digest(await f.blobs[0].text()),digest(f.bytes['final-v1']));
});

test('missing report CAS requests explicit repair and never repairs during download',async t=>{
  const f=fixture(t);
  f.fetchCall.mock.mockImplementation(async url=>{
    f.urls.push(url);
    return new Response(JSON.stringify({error:'report file missing'}),{status:404,headers:{'Content-Type':'application/json'}});
  });
  await assert.rejects(f.click(button(reportDownloads(f.state.snap),'en')),/report file missing.*CAS 丢失时需显式修复后重试/);
  assert.deepEqual(f.urls,['/api/runs/run-A/export?format=report&report_id=final-v1&language=en']);
  assert.deepEqual(f.blobs,[]);assert.deepEqual(f.saved,[]);
});

test('on-request delivery has no default translation debt but pending errors remain visible',()=>{
  const optional={run:{id:'run-A',status:'completed',report_policy:'on_request'},reports:[],result:{status:'success'}};
  assert.match(reportDownloads(optional),/按需报告 · 未请求时无需双语归档/);
  assert.doesNotMatch(reportDownloads(optional),/未归档|待补译|交付待处理/);
  const partial={...optional,reports:[{...report,translation_status:'translation_missing',missing_languages:['en'],files:report.files.slice(0,1)}]};
  assert.match(reportDownloads(partial),/English 按需生成/);
  assert.equal(button(reportDownloads(partial),'en'),undefined);
  for(const pause_reason of ['report_delivery_error','report_delivery_no_progress']){
    const pending={...optional,run:{...optional.run,status:'paused',pause_reason},report_delivery:{pending:true,error:'provider <error>'}};
    const html=reportDownloads(pending);
    assert.match(html,/报告交付待处理/);assert.match(html,/业务结果：成功/);
    assert.match(html,/交付错误：provider &lt;error&gt;/);
    assert.match(html,/现有“恢复运行”按钮/);
  }
});


test('explicit CAS repair posts once and refreshes the existing Run without changing business state',async t=>{
  const f=fixture(t);
  f.state.snap=snap([{...report,files:[]}]);
  f.state.snap.result.status='success';
  const before=JSON.stringify(f.state.snap),requests=[];
  f.fetchCall.mock.mockImplementation(async (url,init)=>{
    requests.push({url,init});
    return Response.json({complete:true,pending:false});
  });
  const views=[reportDownloads(f.state.snap),artifactsPanel(f.state.snap)];
  assert.deepEqual(requests,[],'rendering never starts a repair');
  for(const html of views){
    const el=repairButton(html);assert.deepEqual(el,{dataset:{run:'run-A'}});
    assert.equal(await f.dispatch('report-repair',el),true);
  }
  assert.deepEqual(requests,Array.from({length:2},()=>({url:'/api/runs/run-A/reports/repair',init:{method:'POST',headers:{'Content-Type':'application/json'},body:'{}'}})));
  assert.deepEqual(f.refreshes,['run-A','run-A']);
  assert.equal(f.notes.length,2);for(const note of f.notes)assert.match(note,/报告 CAS 修复完成/);
  assert.equal(JSON.stringify(f.state.snap),before,'the refreshed server snapshot owns delivery and result state');
  assert.deepEqual(f.saved,[]);
});

test('pending CAS repair is visible and never starts resume or model work',async t=>{
  const f=fixture(t);
  f.state.snap={...snap([]),report_delivery:{pending:true,error:'translation missing'},run:{id:'run-A',status:'paused',pause_reason:'report_delivery_error'}};
  f.fetchCall.mock.mockImplementation(async (url,init)=>{
    f.urls.push(url);assert.equal(init.method,'POST');assert.equal(init.body,'{}');
    return Response.json({complete:false,pending:true});
  });
  await f.dispatch('report-repair',repairButton(reportDownloads(f.state.snap)));
  assert.deepEqual(f.urls,['/api/runs/run-A/reports/repair']);
  assert.deepEqual(f.refreshes,['run-A']);assert.match(f.notes[0],/报告 CAS 修复仍待处理/);
  assert.match(f.notes[0],/现有恢复入口/);
  assert.equal(f.state.snap.report_delivery.error,'translation missing');
});

test('stale, unbound and historical repair controls never write another Run',async t=>{
  const f=fixture(t),el={dataset:{run:'run-A'}};
  f.state.snap=snap([report],'run-B');await f.dispatch('report-repair',el);
  f.state.selected='run-B';await f.dispatch('report-repair',el);
  await f.dispatch('report-repair',{dataset:{}});
  f.state.selected='run-A';f.state.snap={...snap([{...report,files:[]}]),history_sequence:7};
  await f.dispatch('report-repair',el);
  assert.equal(repairButton(reportDownloads(f.state.snap)),undefined,'replay stays read-only');
  assert.deepEqual(f.urls,[]);assert.deepEqual(f.refreshes,[]);
  assert.equal(repairButton(reportDownloads({...snap([]),run:{id:'run-A',report_policy:'on_request'}})),undefined);
  assert.equal(repairButton(reportDownloads(snap([{...report,source_status:'not_checked',files:[]}]))),undefined);
});

test('repair HTTP errors or incomplete acknowledgements do not claim completion',async t=>{
  const f=fixture(t);
  for(const response of [Response.json({error:'report source changed'},{status:409}),Response.json({})]){
    f.fetchCall.mock.mockImplementation(async ()=>response);
    await assert.rejects(f.dispatch('report-repair',{dataset:{run:'run-A'}}),/report source changed|回执不完整/);
  }
  assert.deepEqual(f.notes,[]);assert.deepEqual(f.refreshes,[]);
});

test('navigation during repair scopes refresh and completion feedback to the original view',async t=>{
  const f=fixture(t),waiting=Promise.withResolvers(),started=Promise.withResolvers();
  f.fetchCall.mock.mockImplementation(async ()=>{started.resolve();return waiting.promise});
  const repairing=f.dispatch('report-repair',{dataset:{run:'run-A'}});
  await started.promise;f.navigation.value++;
  waiting.resolve(Response.json({complete:true,pending:false}));await repairing;
  assert.deepEqual(f.refreshes,[]);assert.deepEqual(f.notes,[]);
});


test('repair awaits the existing refresh callback before announcing completion',async t=>{
  const f=fixture(t),started=Promise.withResolvers(),refreshed=Promise.withResolvers();
  f.state.snap=snap([{...report,files:[]}]);
  f.state.snap.result.status='success';
  const loaded={...snap(),result:{status:'success'},report_delivery:{pending:false}};
  f.fetchCall.mock.mockImplementation(async ()=>Response.json({complete:true,pending:false}));
  f.refreshRun.mock.mockImplementation(async run=>{
    assert.equal(run,'run-A');started.resolve();await refreshed.promise;f.state.snap=loaded;
  });
  const repairing=f.dispatch('report-repair',repairButton(reportDownloads(f.state.snap)));
  await started.promise;
  assert.deepEqual(f.notes,[],'completion feedback waits for the existing refresh');
  assert.ok(repairButton(reportDownloads(f.state.snap)));
  refreshed.resolve();await repairing;
  assert.equal(f.refreshRun.mock.callCount(),1);
  assert.equal(f.state.snap,loaded,'the refresh callback supplies the server snapshot');
  assert.equal(repairButton(reportDownloads(f.state.snap)),undefined);
  assert.match(f.notes[0],/报告 CAS 修复完成/);
  assert.equal(f.state.snap.result.status,'success');
});

test('refresh failure preserves the repair acknowledgement and does not repeat the POST',async t=>{
  const f=fixture(t);
  f.fetchCall.mock.mockImplementation(async (url,init)=>{f.urls.push(url);assert.equal(init.method,'POST');return Response.json({complete:true,pending:false})});
  f.refreshRun.mock.mockImplementation(async ()=>{throw new Error('workspace read interrupted')});
  await f.dispatch('report-repair',{dataset:{run:'run-A'}});
  assert.deepEqual(f.urls,['/api/runs/run-A/reports/repair']);
  assert.equal(f.refreshRun.mock.callCount(),1);
  assert.match(f.notes[0],/报告 CAS 修复完成.*状态刷新失败：workspace read interrupted/);
});

test('navigation while refreshing does not announce completion in the new view',async t=>{
  const f=fixture(t),started=Promise.withResolvers(),refreshed=Promise.withResolvers();
  f.fetchCall.mock.mockImplementation(async ()=>Response.json({complete:true,pending:false}));
  f.refreshRun.mock.mockImplementation(async ()=>{started.resolve();await refreshed.promise});
  const repairing=f.dispatch('report-repair',{dataset:{run:'run-A'}});
  await started.promise;f.navigation.value++;
  f.state.selected='run-B';f.state.snap=snap([report],'run-B');
  refreshed.resolve();await repairing;
  assert.deepEqual(f.notes,[]);assert.equal(f.state.snap.run.id,'run-B');
});
