// Server-only real Store/API/SSE layout acceptance; one fixed headed browser launch.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import {createRequire} from 'node:module';
import {pathToFileURL} from 'node:url';

const require=createRequire(import.meta.url),sdk=process.env.TRACE_CLOAKBROWSER_NODE_MODULE;
assert.ok(sdk&&process.env.CLOAKBROWSER_BINARY_PATH&&process.env.DISPLAY,'fixed SDK/binary and headed DISPLAY required');
assert.ok(fs.existsSync(process.env.CLOAKBROWSER_BINARY_PATH),'fixed browser binary is absent');
const entry=require.resolve(sdk);
let directory=path.dirname(entry),manifest;
for(let i=0;i<5;i++){
  const file=path.join(directory,'package.json');
  if(fs.existsSync(file)){
    const candidate=JSON.parse(fs.readFileSync(file,'utf8'));
    if(candidate.name==='cloakbrowser'){manifest=candidate;break}
  }
  directory=path.dirname(directory);
}
assert.equal(manifest?.version,'0.6.4');
const {launch}=await import(pathToFileURL(entry));
const {base,ids,output,sqlite}=JSON.parse(process.env.TRACE_P0_FIXTURE);
fs.mkdirSync(output,{recursive:true});
const report={sdk:manifest.version,headed:true,sqlite,scope:'real fixture Store -> API/SSE -> application layout; no real worker execution or provider-quality claim',views:[],checks:[],errors:[],screenshots:[]};
const stage=name=>process.stderr.write('FRONTEND_LAYOUT '+name+'\n');
const frame=page=>page.evaluate(()=>new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(resolve))));
const browser=await launch({headless:false,args:['--no-sandbox','--window-size=1440,1000']});
let page;

async function screenshot(name){
  const filename='frontend-layout-'+name+'.png';
  await page.screenshot({path:path.join(output,filename)});
  report.screenshots.push(filename);
}
// Use the same native disclosure and reconciliation path as a keyboard/touch user.
async function menuAction(container,name){
  const action=container.locator('[data-action="'+name+'"]').first();
  const menu=action.locator('xpath=ancestor::details[1]');
  assert.equal(await menu.count(),1,'secondary action must live in a native disclosure: '+name);
  const id=await menu.getAttribute('id');assert.ok(id,'action menu requires stable identity');
  if(!await menu.evaluate(element=>element.open))await menu.locator(':scope > summary').click();
  await page.evaluate(async()=>{
    const [{state},{renderPage},{redraw}]=await Promise.all([import('/app.js'),import('/views.js'),import('/interactions.js')]);
    redraw(state,renderPage(state),true);
  });
  assert.equal(await page.locator('[id="'+id+'"]').evaluate(element=>element.open),true,'render closed an expanded action menu');
  await action.click();
}
// P1 browser fixture pattern: delay an actual fetched response; never replace it.
async function holdEvidenceResponse(match,method='GET'){
  await page.evaluate(({match,method})=>Object.assign(window.__layoutDelay,{match,method,held:0,returned:0,status:0}),{match,method});
}
async function releaseEvidenceResponse(){
  await page.evaluate(()=>{const delay=window.__layoutDelay;delay.match='';for(const release of delay.releases.splice(0))release()});
  await page.waitForFunction(()=>window.__layoutDelay.returned===1);
  await frame(page);
}
async function overviewMetrics(){
  return page.evaluate(()=>{
    const rect=selector=>document.querySelector(selector).getBoundingClientRect().toJSON();
    const rows=[...document.querySelectorAll('.recent .session-row')];
    return {theme:document.documentElement.dataset.theme,form:rect('.new-run'),goal:rect('#new-goal'),
      rows:rows.map(element=>element.getBoundingClientRect().height),
      goalResize:getComputedStyle(document.getElementById('new-goal')).resize,
      disclosures:rows.map(element=>({id:element.querySelector('details')?.id,open:element.querySelector('details')?.open})),
      fileInput:document.getElementById('input-files')?.type};
  });
}
async function readyRun(){
  await page.waitForFunction(async id=>{
    const {state}=await import('/app.js');
    return !state.runLoading&&state.snap?.run.id===id&&state.taskTab==='activity'&&document.querySelector('.conversation [data-message-id]');
  },ids[0]);
  await frame(page);
}
async function resetScroll(resetTabs=true){
  await page.evaluate(resetTabs=>{
    document.getElementById('workspace').scrollTo({top:0,left:0,behavior:'instant'});
    window.scrollTo({top:0,left:0,behavior:'instant'});
    if(resetTabs)document.querySelector('.task-tabs')?.scrollTo({left:0,behavior:'instant'});
  },resetTabs);
  await frame(page);
}
async function evidenceView(name,width){
  await page.locator('.evidence-desk .catalog-row').first().waitFor();
  await resetScroll(false);
  const desk=page.locator('.evidence-desk');
  if(width===390)await desk.evaluate(el=>el.scrollIntoView({block:'start',behavior:'instant'}));
  await frame(page);
  const metrics=await desk.evaluate(desk=>{
    const workspace=document.querySelector('#workspace');
    const row=desk.querySelector('.catalog-row');
    const controls=[...desk.querySelectorAll('.catalog-modes a,.catalog-modes button')];
    const boxes=controls.map(el=>el.getBoundingClientRect());
    const origin=row.querySelector('.catalog-origin').getBoundingClientRect();
    const audit=row.querySelector('.catalog-audit').getBoundingClientRect();
    return {scope:desk.getAttribute('aria-label'),active:controls.filter(el=>el.matches('[aria-current="page"],[aria-pressed="true"]')).length,
      bothVisible:boxes.length===2&&boxes.every(box=>box.width>0&&box.left>=0&&box.right<=innerWidth+1)&&boxes[0].right<=boxes[1].left+1,
      proofVisible:Math.max(origin.top,audit.top)<innerHeight&&Math.min(origin.top,audit.top)>=0,
      separate:origin.right<=audit.left+1||origin.bottom<=audit.top+1,
      overflow:Math.max(document.documentElement.scrollWidth-innerWidth,workspace.scrollWidth-workspace.clientWidth,desk.scrollWidth-desk.clientWidth)};
  });
  assert.ok(metrics.bothVisible&&metrics.active===1&&metrics.proofVisible&&metrics.separate&&metrics.overflow<=2,name+' '+width+' '+JSON.stringify(metrics));
  assert.equal(await page.locator('#notice').count(),1);
  assert.equal(await page.locator('#message-form').count(),0);
  report.checks.push({kind:name,width,...metrics});
  await screenshot(name+'-'+width);
}
async function layout(){
  return page.evaluate(()=>{
    const rect=element=>element.getBoundingClientRect().toJSON();
    const body=document.body,owner=document.getElementById('workspace'),pane=document.querySelector('.conversation');
    const heading=document.querySelector('.workspace-dialogue-head'),inspector=document.querySelector('.task-inspector');
    const notice=document.getElementById('notice'),composer=document.getElementById('message-form');
    const bounds=rect(pane),title=rect(heading),tabs=rect(document.querySelector('.task-tabs'));
    const x=bounds.left+bounds.width/2,y=Math.max(bounds.top,title.bottom,tabs.bottom)+24;
    const hit=document.elementFromPoint(x,y),style=getComputedStyle(body);
    return {
      width:innerWidth,height:innerHeight,documentWidth:document.documentElement.scrollWidth,
      workspaceWidth:owner.clientWidth,workspaceScrollWidth:owner.scrollWidth,
      theme:document.documentElement.dataset.theme,background:style.backgroundColor,foreground:style.color,
      shell:rect(document.querySelector('.shell')),rail:rect(document.querySelector('.rail')),masthead:rect(document.querySelector('.masthead')),
      pane:bounds,inspector:rect(inspector),heading:title,
      paneHit:y<innerHeight&&pane.contains(hit),resize:getComputedStyle(pane).resize,
      outerOverflow:getComputedStyle(owner).overflowY,
      duplicateHeading:getComputedStyle(document.querySelector('.page-heading')).display,
      notice:{count:document.querySelectorAll('#notice').length,parent:notice.parentElement.id,position:getComputedStyle(notice).position,hidden:notice.hidden,height:rect(notice).height,hostHeight:rect(notice.parentElement).height},
      readerHasComposer:!!heading.querySelector('form,textarea,input,select,#run-mailbox'),
      rightControls:!!composer&&['message-content','input-files','message-kind','run-mailbox'].every(id=>inspector.contains(document.getElementById(id))),
      dialogueFirst:heading.firstElementChild.id==='workspace-notice'&&heading.nextElementSibling===pane,
      infiniteAnimations:document.getAnimations().filter(animation=>animation.effect?.getTiming().iterations===Infinity).length,
    };
  });
}
function checkLayout(observation,label){
  assert.ok(observation.documentWidth<=observation.width+2,label+': document overflows horizontally: '+JSON.stringify(observation));
  assert.ok(observation.workspaceScrollWidth<=observation.workspaceWidth+2,label+': workspace overflows horizontally: '+JSON.stringify(observation));
  assert.equal(observation.notice.count,1,label+': duplicate live region');
  assert.equal(observation.notice.parent,'workspace-notice',label+': notice outside reader');
  assert.ok(!['fixed','sticky','absolute'].includes(observation.notice.position),label+': notice is out of flow');
  if(observation.notice.hidden){assert.equal(observation.notice.height,0);assert.equal(observation.notice.hostHeight,0)}
  assert.ok(observation.dialogueFirst&&!observation.readerHasComposer&&observation.rightControls,label+': reader/composer boundary changed');
  assert.equal(observation.duplicateHeading,'none',label+': duplicate global heading in task detail');
  assert.equal(observation.resize,'vertical',label+': native transcript resize lost');
  assert.ok(observation.pane.height>=240&&observation.pane.width>=240,label+': insufficient reading area');
  assert.equal(observation.infiniteAnimations,0,label+': decorative looping motion');
  if(observation.width>900){
    assert.ok(observation.inspector.left>=observation.pane.right+10,label+': inspector is not beside reader');
    assert.ok(observation.inspector.width>=270,label+': inspector too narrow');
    assert.ok(observation.paneHit,label+': reading surface covered');
  }else{
    assert.ok(observation.inspector.top>=observation.pane.bottom,label+': narrow inspector overlaps reader');
  }
  if(observation.width>700){
    assert.ok(observation.masthead.left>=observation.rail.right-1,label+': header covers navigation');
    assert.equal(observation.outerOverflow,'auto',label+': desktop workspace lost its scroll owner');
  }
}

try{
  const context=await browser.newContext({viewport:{width:1440,height:1000},reducedMotion:'no-preference'});
  await context.grantPermissions(['clipboard-read','clipboard-write']);
  await context.addInitScript(()=>{
    window.__layoutErrors=[];
    window.__layoutOpens=[];
    window.__layoutDelay={match:'',method:'GET',held:0,returned:0,status:0,releases:[]};
    const originalFetch=window.fetch.bind(window);
    window.fetch=async(input,options)=>{
      const response=await originalFetch(input,options),url=typeof input==='string'?input:input.url,delay=window.__layoutDelay;
      if(delay.match&&url.includes(delay.match)&&(options?.method||'GET')===delay.method&&!delay.held){
        delay.held++;delay.status=response.status;
        await new Promise(resolve=>delay.releases.push(resolve));delay.returned++;
      }
      return response;
    };
    addEventListener('error',event=>window.__layoutErrors.push(event.message));
    addEventListener('unhandledrejection',event=>window.__layoutErrors.push(String(event.reason)));
    const Native=window.EventSource;
    window.EventSource=class extends Native{
      constructor(...args){super(...args);this.addEventListener('open',()=>window.__layoutOpens.push(String(args[0])))}
    };
  });
  page=await context.newPage();
  page.on('pageerror',error=>report.errors.push(error.message));
  const themes={paper:'rgb(234, 231, 224)',white:'rgb(246, 246, 245)',black:'rgb(17, 17, 17)'};
  stage('overview and three palettes');
  await page.goto(base+'/#overview');
  await page.waitForSelector('#new-run-form');
  await page.waitForFunction(async()=>{const {state}=await import('/app.js');return state.runsLoaded&&state.config});
  assert.equal(await page.locator('.stats .stat').count(),4);
  assert.equal(await page.locator('.nav-group').count(),2);
  for(const theme of Object.keys(themes)){
    await page.selectOption('#theme-select',theme);await frame(page);
    assert.equal(await page.evaluate(()=>getComputedStyle(document.body).backgroundColor),themes[theme]);
    assert.equal(await page.evaluate(()=>localStorage.getItem('trace.theme')),theme);
    const positions=await page.evaluate(()=>{
      const box=selector=>document.querySelector(selector).getBoundingClientRect().toJSON();
      return {intro:box('.overview-intro'),stats:box('.stats'),form:box('.new-run'),recent:box('.recent')};
    });
    assert.ok(positions.stats.top>=positions.intro.bottom&&positions.form.top>=positions.stats.bottom);
    assert.ok(Math.abs(positions.form.top-positions.recent.top)<2,'overview panels must share a baseline');
    const density=await overviewMetrics();
    assert.ok(density.form.height<=550,'creation form remains unnecessarily tall: '+JSON.stringify(density));
    assert.ok(density.goal.height>=100&&density.goal.height<=120,'goal editor lost its balanced default size');
    assert.equal(density.goalResize,'vertical','goal must retain native resize');
    assert.ok(density.rows.length>0&&density.rows.every(height=>height>=60&&height<=84),'recent sessions are not compact: '+JSON.stringify(density));
    assert.ok(density.disclosures.every(menu=>menu.id&&!menu.open),'recent actions must start collapsed with stable identity');
    assert.equal(new Set(density.disclosures.map(menu=>menu.id)).size,density.disclosures.length,'recent menu identities collide');
    assert.equal(density.fileInput,'file');
    report.checks.push({kind:'overview-density',...density});
    await screenshot('overview-'+theme);
  }

  stage('archive navigation into real run');
  await page.locator('a[data-page="history"]').click();
  await page.waitForSelector('#run-archive-list');
  await page.locator(`[data-action="select"][data-id="${ids[0]}"]`).first().click();
  await readyRun();
  await page.waitForFunction(id=>window.__layoutOpens.some(url=>url.includes('/'+id+'/events')),ids[0]);
  const viewportSizes=[{width:1440,height:1000},{width:1100,height:900},{width:768,height:1024},{width:390,height:844}];
  for(const viewport of viewportSizes){
    await page.setViewportSize(viewport);
    for(const theme of Object.keys(themes)){
      const label=viewport.width+'-'+theme;stage(label);
      await page.selectOption('#theme-select',theme);await resetScroll();
      const observation=await layout();checkLayout(observation,label);
      assert.equal(observation.background,themes[theme]);
      if(viewport.width===390){
        assert.ok(observation.pane.top<=390,'narrow first screen still loses too much reading space: '+JSON.stringify(observation));
        assert.ok(observation.heading.height<=64,'reader tools still occupy two bulky rows');
        const navigation=await page.locator('.rail nav').evaluate(element=>[...element.querySelectorAll('a')].map(link=>{
          const bounds=link.getBoundingClientRect();return {text:link.textContent.trim(),width:link.clientWidth,scrollWidth:link.scrollWidth,left:bounds.left,right:bounds.right};
        }));
        assert.equal(navigation.length,6);assert.ok(navigation.every(link=>link.width+1>=link.scrollWidth&&link.left>=0&&link.right<=observation.width+1),'narrow navigation clips a label');
        report.checks.push({kind:'narrow-reading',theme,paneTop:observation.pane.top,headerHeight:observation.heading.height,navigation});
      }
      report.views.push(observation);
      await screenshot('run-'+label);
    }
  }

  stage('single-character user message hover and keyboard action geometry');
  await page.setViewportSize({width:1440,height:1000});await page.selectOption('#theme-select','paper');
  const shortMessage=page.locator('.conversation .message[data-message-id="p0-history-118"]');
  await shortMessage.scrollIntoViewIfNeeded();await shortMessage.hover();await frame(page);
  const shortActions=shortMessage.locator('.message-actions button');assert.equal(await shortActions.count(),3);
  for(let i=0;i<3;i++){
    if(i===0)await shortActions.nth(0).focus();else await page.keyboard.press('Tab');
    assert.equal(await shortActions.nth(i).evaluate(element=>element===document.activeElement),true,'message action is outside keyboard order');
    const action=await shortActions.nth(i).evaluate(element=>{
      const bounds=element.getBoundingClientRect(),body=element.closest('.message').querySelector('.markdown').getBoundingClientRect();
      return {action:element.dataset.action,bounds:bounds.toJSON(),body:body.toJSON(),hit:element.contains(document.elementFromPoint(bounds.x+bounds.width/2,bounds.y+bounds.height/2))};
    });
    assert.ok(action.hit&&action.bounds.top>=action.body.bottom-1,'short message actions overlap its text or lose pointer access: '+JSON.stringify(action));
  }
  await shortActions.nth(0).click();assert.equal(await page.evaluate(()=>navigator.clipboard.readText()),'好');
  await shortActions.nth(1).click();assert.match(await page.evaluate(()=>navigator.clipboard.readText()),/message=p0-history-118/);
  await page.waitForFunction(()=>document.getElementById('notice').hidden);
  await screenshot('short-message-actions');
  report.checks.push({kind:'short-message-actions',hoverHit:true,keyboardOrder:true,copyBody:true,copyLink:true});

  stage('right composer drafts, attachments and real queued receipt');
  await page.setViewportSize({width:1440,height:1000});await page.selectOption('#theme-select','paper');
  await resetScroll();
  const draft='Frontend layout draft '+ids[0];
  await page.locator('#message-content').fill(draft);
  await page.selectOption('#message-kind','follow-up');
  await page.locator('#input-files').setInputFiles({name:'layout-input.txt',mimeType:'text/plain',buffer:Buffer.from('layout attachment draft')});
  await page.locator('#task-tab-planner').click();
  await page.waitForSelector('[data-task-group="pending"]');
  assert.equal(await page.locator('#message-form').count(),0,'non-activity tabs must not mount a second composer');
  await page.locator('#task-tab-activity').click();await readyRun();
  assert.equal(await page.locator('#message-content').inputValue(),draft);
  assert.equal(await page.locator('#message-kind').inputValue(),'follow-up');
  assert.match(await page.locator('[data-input-draft]').innerText(),/layout-input\.txt/);
  stage('attachment focus survives a structural Store/SSE refresh');
  await page.locator('[data-action="remove-input"]').focus();
  const planLabel=await page.locator('#task-tab-planner').innerText();
  await page.evaluate(()=>{window.__layoutAttachmentButton=document.activeElement});
  const reportCount=await page.evaluate(async()=>{const {state}=await import('/app.js');return state.snap.child_reports.length});
  const settled=await fetch(base+'/_p0/report?id='+encodeURIComponent(ids[0]),{method:'POST'});
  assert.equal(settled.status,204);
  await page.waitForFunction(async count=>{const {state}=await import('/app.js');return state.snap.child_reports.length===count+1},reportCount);
  await page.waitForFunction(label=>document.getElementById('task-tab-planner').textContent!==label,planLabel);
  await frame(page);
  assert.equal(await page.locator('#message-content').inputValue(),draft);
  assert.equal(await page.locator('#message-kind').inputValue(),'follow-up');
  assert.match(await page.locator('[data-input-draft]').innerText(),/layout-input\.txt/);
  assert.equal(await page.evaluate(()=>document.activeElement?.dataset.action),'remove-input','structural SSE refresh lost attachment keyboard focus');
  assert.equal(await page.evaluate(()=>document.activeElement===window.__layoutAttachmentButton),true,'unchanged attachment button was recreated');
  report.checks.push({kind:'attachment-sse',structuralReport:true,draft:true,messageKind:true,focus:true});
  await page.locator('[data-action="remove-input"]').click();
  assert.equal(await page.locator('[data-input-draft] [data-action="remove-input"]').count(),0);
  await page.selectOption('#message-kind','steer');
  const receipt=page.waitForResponse(response=>response.url()===base+'/api/runs/'+ids[0]+'/steer'&&response.request().method()==='POST');
  await page.locator('#message-form button.primary').click();
  const response=await receipt;assert.equal(response.status(),200);
  const ack=await response.json();
  assert.ok(ack.accepted&&ack.operation_id&&ack.message_id&&ack.status==='queued','real queued receipt expected');
  await page.waitForFunction(()=>document.querySelector('#message-content').value==='');
  await page.locator('#run-mailbox>summary').click();
  await page.locator('#run-mailbox .queue-message').filter({hasText:draft}).waitFor();
  assert.equal(await page.locator('#run-mailbox .queue-message').filter({hasText:draft}).count(),1);
  await resetScroll();await screenshot('composer-queue');
  report.checks.push({kind:'composer',draftAcrossTabs:true,attachmentAcrossTabs:true,operation:ack.operation_id,queued:true});

  stage('notice flow, SSE identity and independent reader height');
  await menuAction(page.locator('.task-file-actions'),'copy-link');
  await page.waitForFunction(()=>!document.getElementById('notice').hidden);
  const before=await page.evaluate(()=>{
    window.__layoutNotice=document.getElementById('notice');
    const owner=document.getElementById('workspace'),pane=document.querySelector('.conversation');
    return {outer:owner.scrollTop,notice:window.__layoutNotice.getBoundingClientRect().top,height:pane.getBoundingClientRect().height};
  });
  await page.locator('#workspace').evaluate(el=>{el.scrollTop+=72});await frame(page);
  const moved=await page.evaluate(()=>({outer:document.getElementById('workspace').scrollTop,notice:document.getElementById('notice').getBoundingClientRect().top,height:document.querySelector('.conversation').getBoundingClientRect().height}));
  assert.ok(moved.outer-before.outer>=40,'fixture must allow outer scrolling');
  assert.ok(Math.abs(before.notice-moved.notice-(moved.outer-before.outer))<=2,'notice must scroll away with the reader');
  assert.ok(Math.abs(before.height-moved.height)<=1,'outer scroll resized transcript');
  const batch='layout-'+Date.now();
  await page.evaluate(async({id,batch})=>{
    const response=await fetch('/_p0/stream?id='+encodeURIComponent(id)+'&batch='+encodeURIComponent(batch),{method:'POST'});
    if(!response.ok)throw Error('fixture stream failed: '+response.status);
  },{id:ids[0],batch});
  await page.waitForFunction(batch=>document.querySelector('.conversation').textContent.includes('P0FRAME_'+batch+'_7'),batch);
  assert.ok(await page.evaluate(()=>document.getElementById('notice')===window.__layoutNotice&&document.querySelectorAll('#notice').length===1));
  await page.waitForFunction(()=>document.getElementById('notice').hidden);
  assert.deepEqual(await page.locator('#workspace-notice').evaluate(el=>({host:el.offsetHeight,notice:el.firstElementChild.offsetHeight})),{host:0,notice:0});
  report.checks.push({kind:'notice',flow:true,stableReaderHeight:true,sseIdentity:true,hiddenNoSpace:true});

  stage('compact directions and complete graph entry');
  await page.locator('.exploration-preview').scrollIntoViewIfNeeded();
  for(const id of ['goal','task:todo-ready','task:task-running']){
    assert.equal(await page.locator(`.exploration-preview [data-chain-node="${id}"]`).count(),1,'known current direction missing: '+id);
  }
  assert.ok(await page.locator('.exploration-preview .exploration-edge').count()>0);
  await page.locator('.task-exploration [data-action="task-tab"]').click();
  await page.waitForSelector('.exploration-view');
  await screenshot('full-exploration');
  stage('native graph type disclosure survives local filtering and restores keyboard focus');
  const types=page.locator('.exploration-view .exploration-types');
  const typeID=await types.getAttribute('id');assert.ok(typeID);
  assert.equal(await types.evaluate(element=>element.open),false);
  await types.locator(':scope > summary').focus();await page.keyboard.press('Enter');
  await page.locator('.exploration-type-list [data-command="kind"][data-kind="child_report"]').click();
  assert.equal(await types.getAttribute('id'),typeID);
  assert.equal(await types.evaluate(element=>element.open),true,'local graph replacement lost disclosure state');
  assert.equal(await page.evaluate(()=>document.activeElement?.dataset.kind),'child_report','local graph filtering lost keyboard focus');
  assert.equal(await page.locator('.exploration-type-list [data-kind="child_report"]').getAttribute('aria-pressed'),'true');
  assert.match(await types.locator(':scope > summary').innerText(),/子报告/,'selected type is absent from the collapsed summary');
  await types.locator(':scope > summary').focus();await page.keyboard.press('Enter');
  assert.equal(await types.evaluate(element=>element.open),false);
  await page.locator('.exploration-legend [data-command="kind"][data-kind=""]').click();
  assert.equal(await types.evaluate(element=>element.open),false);
  report.checks.push({kind:'graph-type-disclosure',stableIdentity:true,localOpenState:true,keyboardFocus:true,selectedSummary:true});

  stage('long report dialog keeps its close action reachable after scrolling');
  await page.locator('.exploration-legend [data-command="kind"][data-kind=""]').click();
  for(const width of [1440,390]){
    await page.setViewportSize({width,height:width===1440?1000:844});
    await page.locator('.exploration-view .exploration-node.child_report').first().click();
    await page.locator('#detail-dialog summary').filter({hasText:'回执原始记录'}).click();
    await page.locator('#detail-dialog').evaluate(dialog=>{dialog.scrollTop=dialog.scrollHeight});await frame(page);
    const dialog=await page.locator('#detail-dialog').evaluate(element=>{
      const close=element.querySelector('#close-dialog'),button=close.getBoundingClientRect(),bounds=element.getBoundingClientRect();
      return {top:element.scrollTop,button:button.toJSON(),bounds:bounds.toJSON(),height:innerHeight,hit:close.contains(document.elementFromPoint(button.x+button.width/2,button.y+button.height/2))};
    });
    assert.ok(dialog.top>80,'report fixture did not exercise dialog scrolling: '+JSON.stringify(dialog));
    assert.ok(dialog.hit&&dialog.button.top>=Math.max(0,dialog.bounds.top)&&dialog.button.bottom<=Math.min(dialog.height,dialog.bounds.bottom),'dialog close button scrolled out of reach: '+JSON.stringify(dialog));
    await screenshot('report-dialog-scrolled-'+width);
    await page.mouse.click(dialog.button.x+dialog.button.width/2,dialog.button.y+dialog.button.height/2);
    assert.equal(await page.locator('#detail-dialog').evaluate(element=>element.open),false);
  }
  report.checks.push({kind:'long-dialog',widths:[1440,390],realReport:true,scrolled:true,closeHit:true});
  stage('narrow tab remount reveals the selected tab without vertical scrolling');
  for(const tab of ['events','planner']){
    await page.locator('#task-tab-activity').click();await readyRun();await resetScroll();
    await page.locator('.task-tabs').evaluate(element=>{element.scrollLeft=element.scrollWidth});await frame(page);
    const scrollBefore=await page.evaluate(()=>({page:window.scrollY,workspace:document.getElementById('workspace').scrollTop}));
    await page.locator('#task-tab-'+tab).click();
    await page.waitForFunction(async tab=>{const {state}=await import('/app.js');return state.taskTab===tab},tab);await frame(page);
    const selected=await page.locator('#task-tab-'+tab).evaluate(element=>{
      const bounds=element.getBoundingClientRect(),tabs=element.closest('.task-tabs').getBoundingClientRect();
      return {visible:bounds.left>=tabs.left-1&&bounds.right<=tabs.right+1,current:element.getAttribute('aria-current'),left:element.closest('.task-tabs').scrollLeft,page:window.scrollY,workspace:document.getElementById('workspace').scrollTop};
    });
    assert.ok(selected.visible&&selected.left>0&&selected.current==='page','selected narrow tab is outside its viewport: '+JSON.stringify(selected));
    assert.deepEqual({page:selected.page,workspace:selected.workspace},scrollBefore,'revealing a tab scrolled the page vertically');
  }
  report.checks.push({kind:'narrow-tabs',width:390,tabs:['events','planner'],currentVisible:true,noVerticalScroll:true});
  await page.setViewportSize({width:1440,height:1000});
  await page.locator('#task-tab-activity').click();await readyRun();await resetScroll();

  stage('finite motion and reduced-motion dialog');
  await menuAction(page.locator('.task-file-actions'),'session-rename');
  await page.waitForSelector('#session-title');
  const normal=await page.locator('#detail-dialog').evaluate(el=>({name:getComputedStyle(el).animationName,duration:getComputedStyle(el).animationDuration}));
  assert.equal(normal.name,'detail-enter');assert.ok(parseFloat(normal.duration)>0&&parseFloat(normal.duration)<=.2);
  await page.locator('#close-dialog').click();
  await page.emulateMedia({reducedMotion:'reduce'});
  await menuAction(page.locator('.task-file-actions'),'session-rename');
  await page.waitForSelector('#session-title');
  const reduced=await page.evaluate(()=>({matches:matchMedia('(prefers-reduced-motion: reduce)').matches,dialog:getComputedStyle(document.getElementById('detail-dialog')).animationName,nav:getComputedStyle(document.querySelector('a[data-page="history"]')).transitionDuration}));
  assert.ok(reduced.matches);assert.equal(reduced.dialog,'none');assert.ok(reduced.nav.split(',').every(duration=>parseFloat(duration)===0));
  await screenshot('reduced-motion-dialog');await page.locator('#close-dialog').click();
  await page.emulateMedia({reducedMotion:'no-preference'});
  report.checks.push({kind:'motion',normal,reduced});

  stage('inside-task panels at desktop and narrow widths');
  for(const width of [1440,390]){
    await page.setViewportSize({width,height:width===1440?1000:844});
    for(const tab of ['planner','assets','evidence','artifacts','result','events']){
      const previousRead=await page.evaluate(async()=>{const {state}=await import('/app.js');return state.workspaceReadAt});
      const workspaceRead=page.waitForResponse(response=>{
        const url=new URL(response.url());
        return url.pathname==='/api/runs/'+ids[0]&&url.searchParams.get('view')==='workspace'&&url.searchParams.get('tab')===tab&&response.status()===200;
      });
      await page.locator('#task-tab-'+tab).click();await (await workspaceRead).finished();
      await page.waitForFunction(async({tab,previousRead})=>{
        const {state}=await import('/app.js');
        return state.taskTab===tab&&state.workspaceReadAt!==previousRead&&!state.runLoading&&!state.eventsLoading&&!state.catalogLoading;
      },{tab,previousRead});
      await page.waitForSelector('.task-tab-panel[aria-labelledby="task-tab-'+tab+'"]');
      await resetScroll(false);
      const current=await page.locator('#task-tab-'+tab).evaluate(element=>{
        const bounds=element.getBoundingClientRect(),tabs=element.closest('.task-tabs').getBoundingClientRect();
        return {visible:bounds.left>=tabs.left-1&&bounds.right<=tabs.right+1,current:element.getAttribute('aria-current')};
      });
      assert.ok(current.visible&&current.current==='page','active task tab is not visible: '+tab);
      const panel=await page.locator('.task-tab-panel').evaluate(element=>{
        const owner=document.getElementById('workspace'),rect=element.getBoundingClientRect();
        return {width:innerWidth,documentWidth:document.documentElement.scrollWidth,
          workspaceWidth:owner.clientWidth,workspaceScrollWidth:owner.scrollWidth,panel:rect.toJSON(),text:element.innerText.length};
      });
      assert.ok(panel.text>0&&panel.panel.width>=240,'task panel content collapsed: '+tab);
      assert.ok(panel.documentWidth<=width+2&&panel.workspaceScrollWidth<=panel.workspaceWidth+2,'task panel overflows: '+tab+' '+JSON.stringify(panel));
      if(tab==='planner'){
        const card=await page.locator('[data-plan-task="todo-ready"]').evaluate(element=>element.getBoundingClientRect().height);
        assert.ok(card>=100&&card<=180,'ordinary planner task remains excessively tall: '+card);
        const longGoalPresent=await page.locator('.plan-goal').filter({hasText:'continuous-dependency-goal-'}).count()>0;assert.ok(longGoalPresent,'long-goal fixture is missing');
        report.checks.push({kind:'planner-density',width,cardHeight:card,longGoalPresent});
      }
      if(tab==='assets'){
        await page.locator('[data-research-tab=exploration]').click();
        const top=await page.locator('.exploration-view .exploration-canvas').evaluate(element=>element.getBoundingClientRect().top);
        assert.ok(top<=(width===1440?600:780),'graph tools still displace the canvas: '+top);
        assert.equal(await page.locator('.exploration-node[data-id="goal"] .exploration-node-state').innerText(),'记录状态：运行中','graph root must identify persisted state rather than imply live execution');
        const recordedState=page.locator('.exploration-view > p.note').filter({hasText:/^记录状态：/});assert.equal(await recordedState.count(),1,'graph footer must expose one recorded-state summary');
        assert.match(await recordedState.innerText(),/^记录状态：运行中 · 阶段验收：/,'graph footer must use the same recorded-state label');
        report.checks.push({kind:'graph-density',width,canvasTop:top,recordedStateLabeled:true});
      }
      if(tab==='events'){
        const details=page.locator('.timeline-source-details');
        assert.equal(await details.evaluate(element=>element.open),false,'source identities should start collapsed');
        assert.match(await details.locator(':scope > summary').innerText(),/联合来源[\s\S]*未核实/,'unconfirmed sources disappeared from the visible summary');
        const read=await page.locator('[data-action="joint-history"]').evaluate(element=>element.getBoundingClientRect().toJSON());
        assert.ok(read.bottom<=(width===390?560:400),'timeline reading remains buried under source metadata');
        report.checks.push({kind:'timeline-density',width,readButton:read});
      }
      assert.equal(await page.locator('#message-form').count(),0,'non-reader panel mounted a second composer');
      report.checks.push({kind:'task-panel',tab,...panel});
      await screenshot('inside-'+tab+'-'+width);
    }
    await page.locator('#task-tab-activity').click();await readyRun();await resetScroll();
    if(width===390){
      await page.locator('.task-context [data-action="continue"]').click();await frame(page);
      assert.equal(await page.evaluate(()=>document.activeElement?.id),'message-content','write shortcut did not focus the existing editor');
      assert.equal(await page.locator('#message-content').count(),1,'write shortcut created a duplicate editor');
      report.checks.push({kind:'narrow-write-shortcut',existingEditorFocused:true});
    }
  }
  await page.setViewportSize({width:1440,height:1000});await resetScroll();

  stage('capability navigation and return to reader');
  for(const [tab,title,selector]of [['provider','模型与 API','.provider-settings-page'],['tools','MCP 管理','.mcp-management'],['skills','Skill 管理','#skill-root-config']]){
    await page.locator('a[data-tab="'+tab+'"]').click();
    await page.waitForSelector(selector,{state:'attached'});
    assert.equal(await page.locator('#page-title').innerText(),title);
    assert.equal(await page.locator('a[data-tab="'+tab+'"]').getAttribute('aria-current'),'page');
    assert.equal(await page.evaluate(()=>document.getElementById('notice')===window.__layoutNotice&&document.getElementById('notice').parentElement.id==='notice-home'),true);
    await screenshot('settings-'+tab);
  }
  await page.locator('a[data-page="history"]').click();
  await page.waitForSelector('#run-archive-list');
  await page.locator(`[data-action="select"][data-id="${ids[0]}"]`).first().click();
  await readyRun();
  assert.equal(await page.evaluate(()=>document.getElementById('notice')===window.__layoutNotice&&document.getElementById('notice').parentElement.id==='workspace-notice'),true);
  stage('long titles remain readable beside session actions');
  const longTitle='布局验收长标题：'+('continuous-worker-settlement-'.repeat(5));
  await page.locator('a[data-page="overview"]').click();
  const renameRow=page.locator('.recent .session-row').first();
  const renameID=await renameRow.locator('.run-card').getAttribute('data-id');
  await menuAction(renameRow,'session-rename');
  await page.locator('#session-title').fill(longTitle);
  const renameResponse=page.waitForResponse(response=>new URL(response.url()).pathname==='/api/runs/'+renameID&&response.request().method()==='PATCH');
  await page.locator('#session-name-form button').click();
  assert.equal((await renameResponse).status(),200);
  await page.waitForFunction(async({id,title})=>{const {state}=await import('/app.js');return state.runs.find(run=>run.id===id)?.title===title},{id:renameID,title:longTitle});
  await page.locator('#close-dialog').click();
  for(const width of [1440,390]){
    await page.setViewportSize({width,height:width===1440?1000:844});
    for(const view of ['overview','history']){
      await page.locator('a[data-page="'+view+'"]').click();
      await page.waitForFunction(async view=>{const {state}=await import('/app.js');return state.page===view&&!state.historyDetail&&location.hash==='#'+view},view);
      await frame(page);
      const card=page.locator('.run-card[data-id="'+renameID+'"]');
      await card.evaluate(element=>element.scrollIntoView({block:'center'}));await frame(page);
      assert.equal(await card.locator('.session-name').innerText(),longTitle);
      const titleLayout=await card.evaluate(element=>{
        const title=element.querySelector('.session-name').getBoundingClientRect(),row=element.closest('.session-row');
        const card=element.getBoundingClientRect(),actions=row.querySelector('.session-actions').getBoundingClientRect();
        const owner=document.getElementById('workspace');
        return {titleWidth:title.width,titleHeight:title.height,separate:card.right<=actions.left+1||card.bottom<=actions.top+1,documentWidth:document.documentElement.scrollWidth,width:innerWidth,workspaceWidth:owner.clientWidth,workspaceScrollWidth:owner.scrollWidth};
      });
      assert.ok(titleLayout.titleWidth>=120&&titleLayout.titleHeight>=18,'long title collapsed: '+JSON.stringify(titleLayout));
      assert.ok(titleLayout.separate&&titleLayout.documentWidth<=width+2,'session actions overlap long title: '+JSON.stringify(titleLayout));
      assert.ok(titleLayout.workspaceScrollWidth<=titleLayout.workspaceWidth+2,'long title overflows the workspace: '+JSON.stringify(titleLayout));
      await screenshot('long-title-'+view+'-'+width);
    }
  }
  report.checks.push({kind:'long-title',realRename:true,overview:true,archive:true,widths:[1440,390]});
  stage('source record, fixed chain and original event across scopes');
  const sourceRun=ids[3];
  for(const width of [1440,390]){
    await page.setViewportSize({width,height:width===1440?1000:844});
    await page.selectOption('#theme-select',width===1440?'paper':'black');
    await page.locator('.rail [data-page="evidence"]').click();
    await page.waitForSelector('.catalog-title[data-action="chain-detail"][data-run="'+sourceRun+'"]');
    assert.equal(await page.locator('#page-title').innerText(),'证据与来源');
    assert.equal(await page.evaluate(async()=>!(await import('/app.js')).state.historyDetail),true);
    await evidenceView('evidence-global-chains',width);
    await page.locator('.catalog-modes a[href="#evidence/records"]').click();
    await page.selectOption('#catalog-relation','all');
    await page.selectOption('#catalog-run',sourceRun);
    await page.locator('#catalog-query').fill('layout-observation');
    const globalRecord=page.locator('.global-records .catalog-row');
    await globalRecord.waitFor();
    assert.equal(await globalRecord.count(),1);
    assert.match(await globalRecord.locator('.catalog-audit').innerText(),/来源未验证/);
    await evidenceView('evidence-global-records',width);
    if(width===1440){
      await page.locator('#catalog-query').fill('');
      const selections=page.locator('.global-records [data-catalog-key]');
      assert.equal(await selections.count(),2,'two real source records exercise partial selection');
      await selections.first().check();
      assert.equal(await page.locator('#catalog-all').isChecked(),false);
      assert.match(await page.locator('.catalog-actions [role="status"]').innerText(),/已选 1 条/);
      await page.locator('#catalog-all').check();
      assert.deepEqual(await selections.evaluateAll(inputs=>inputs.map(input=>input.checked)),[true,true]);
      assert.match(await page.locator('.catalog-actions [role="status"]').innerText(),/已选 2 条/);
      await page.locator('#catalog-all').uncheck();
      assert.deepEqual(await selections.evaluateAll(inputs=>inputs.map(input=>input.checked)),[false,false]);
      assert.match(await page.locator('.catalog-actions [role="status"]').innerText(),/已选 0 条/);
      assert.equal(await page.locator('[data-action="catalog-delete-selected"]').isDisabled(),true);
      await page.locator('#catalog-query').fill('layout-observation');
      report.checks.push({kind:'evidence-checkbox',manual:true,selectAll:true,clearAll:true,counts:true});
    }
    await globalRecord.locator('.catalog-title').click();
    await page.waitForSelector('#detail-dialog[open] .evidence-identity');
    const identity=await page.locator('#dialog-content .evidence-identity').innerText();
    for(const key of [sourceRun,'ev-layout','layout-observation','来源未验证'])assert.ok(identity.includes(key),key);
    await page.locator('#dialog-content .evidence-identity').evaluate(el=>el.scrollIntoView({block:'nearest',behavior:'instant'}));
    await frame(page);
    await screenshot('evidence-source-detail-'+width);
    await page.locator('#close-dialog').click();
    assert.equal(await page.locator('#catalog-query').inputValue(),'layout-observation');
    await page.locator('.catalog-modes a[href="#evidence"]').click();
    await page.waitForSelector('.catalog-modes a[href="#evidence"][aria-current="page"]');
    await page.locator('.rail [data-page="history"]').click();
    await page.locator('#run-archive-list a.session-evidence[href="#history/'+sourceRun+'?tab=evidence"]').click();
    await page.waitForSelector('.task-tab-panel .catalog-title[data-action="chain-detail"][data-run="'+sourceRun+'"]');
    assert.equal(await page.locator('#task-tab-evidence').getAttribute('aria-current'),'page');
    await evidenceView('evidence-task-chains',width);
    await page.locator('.catalog-modes [data-mode="records"]').click();
    assert.equal(await page.locator('#catalog-run').count(),0,'task must not reuse global filters');
    if(width===1440)assert.match(await page.locator('.task-records').innerText(),/未被报告引用/);
    await page.selectOption('#evidence-relation','all');
    await page.selectOption('#evidence-status','unverified');
    await page.locator('#evidence-query').fill('ev-layout');
    await evidenceView('evidence-task-records',width);
    if(width===1440){
      await page.locator('.evidence-desk [data-action="chain-compose"]').click();
      await page.waitForSelector('#detail-dialog[open] #chain-owner');
      assert.equal(await page.locator('#chain-owner').inputValue(),sourceRun,'task owns a new chain by default');
      assert.deepEqual(await page.locator('#chain-compose-form [name="chain-step"]').evaluateAll(inputs=>inputs.map(input=>input.value)),[sourceRun+'/ev-layout',sourceRun+'/ev-selection']);
      await page.locator('#close-dialog').click();
    }
    await page.locator('.catalog-modes [data-mode="chains"]').click();
    await page.waitForSelector('.task-tab-panel .catalog-title[data-action="chain-detail"]');
    await page.locator('.catalog-modes [data-mode="records"]').click();
    assert.equal(await page.locator('#evidence-query').inputValue(),'ev-layout');
    assert.equal(await page.locator('#evidence-status').inputValue(),'unverified');
    const event=page.locator('.task-records .catalog-origin a[href*="event="]');
    const target=new URL(await event.getAttribute('href'),base);
    assert.equal(target.hash.split('?')[0],'#history/'+sourceRun);
    const sequence=new URLSearchParams(target.hash.split('?')[1]).get('event');
    await event.click();
    await page.waitForSelector('#event-'+sequence+'[open]');
    assert.match(await page.locator('#event-'+sequence+' pre').innerText(),/ev-layout/);
    assert.equal(await page.locator('#task-tab-events').getAttribute('aria-current'),'page');
  }
  report.checks.push({kind:'evidence-navigation',sourceEvent:true,taskRoundTrip:true,globalRoundTrip:true});
  stage('evidence dialog ownership across real view switches and native dismissal');
  await page.setViewportSize({width:1440,height:1000});
  await page.selectOption('#theme-select','paper');
  await page.locator('#task-tab-evidence').click();
  await page.locator('.catalog-modes [data-mode="chains"]').click();
  const chainTitle=page.locator('.task-tab-panel .catalog-title[data-action="chain-detail"]').first();
  await chainTitle.waitFor();
  const chainID=await chainTitle.getAttribute('data-id');
  const chainRead='/api/evidence-chains/'+encodeURIComponent(sourceRun)+'/'+encodeURIComponent(chainID);
  for(const action of ['chain-detail','chain-compose'])for(const excursion of ['records','records-roundtrip','task-tab','task-roundtrip']){
    await holdEvidenceResponse(action==='chain-detail'?chainRead:'/api/evidence?run='+encodeURIComponent(sourceRun));
    await page.locator(action==='chain-detail'?'.task-tab-panel .catalog-title[data-action="chain-detail"]':'.evidence-desk [data-action="chain-compose"]').first().click();
    await page.waitForFunction(()=>window.__layoutDelay.held===1);
    assert.equal(await page.evaluate(()=>window.__layoutDelay.status),200);
    if(excursion.startsWith('records')){
      await page.locator('.catalog-modes [data-mode="records"]').click();
      if(excursion==='records-roundtrip')await page.locator('.catalog-modes [data-mode="chains"]').click();
    }else{
      await page.locator('#task-tab-assets').click();
      await page.waitForSelector('.task-tab-panel[aria-labelledby="task-tab-assets"]');
      if(excursion==='task-roundtrip')await page.locator('#task-tab-evidence').click();
    }
    await releaseEvidenceResponse();
    assert.equal(await page.locator('#detail-dialog').evaluate(dialog=>dialog.open),false,action+' '+excursion+' reopened an abandoned view');
    if(excursion==='task-tab')await page.locator('#task-tab-evidence').click();
    if(excursion==='records')await page.locator('.catalog-modes [data-mode="chains"]').click();
    await chainTitle.waitFor();
    await page.waitForFunction(()=>!document.querySelector('.evidence-desk [aria-busy="true"]'));
    report.checks.push({kind:'evidence-view-ownership',action,excursion});
  }
  for(const action of ['chain-reference','chain-evolve']){
    await chainTitle.click();
    await page.waitForSelector('#detail-dialog[open] .evidence-chain-steps');
    await holdEvidenceResponse(chainRead);
    await page.locator('#dialog-content [data-action="'+action+'"]').click();
    await page.waitForFunction(()=>window.__layoutDelay.held===1);
    await page.keyboard.press('Escape');
    assert.equal(await page.locator('#detail-dialog').evaluate(dialog=>dialog.open),false);
    await releaseEvidenceResponse();
    assert.equal(await page.locator('#detail-dialog').evaluate(dialog=>dialog.open),false,action+' reopened after native Escape');
    report.checks.push({kind:'evidence-dialog-owner',action,nativeEscape:true});
  }
  await chainTitle.click();
  await page.waitForSelector('#detail-dialog[open] .evidence-chain-steps');
  await page.locator('#dialog-content [data-action="chain-reference"]').click();
  await page.waitForSelector('#chain-reference-form');
  await page.selectOption('#chain-target',ids[0]);
  await holdEvidenceResponse('/api/runs/'+encodeURIComponent(ids[0])+'/evidence-chain-references','POST');
  await page.locator('#chain-reference-form button.primary').click();
  await page.waitForFunction(()=>window.__layoutDelay.held===1);
  assert.equal(await page.evaluate(()=>window.__layoutDelay.status),200,'mutation must be accepted before dismissal');
  await page.keyboard.press('Escape');
  await releaseEvidenceResponse();
  await page.waitForFunction(()=>!document.querySelector('#chain-reference-form[aria-busy="true"]'));
  assert.equal(await page.locator('#detail-dialog').evaluate(dialog=>dialog.open),false,'accepted reference reopened the dismissed form');
  report.checks.push({kind:'evidence-reference-save',accepted:true,nativeEscape:true,noReopen:true});
  const runtimeErrors=await page.evaluate(()=>window.__layoutErrors);
  report.errors.push(...runtimeErrors);assert.deepEqual(report.errors,[],'browser runtime errors');
  report.checks.push({kind:'navigation',archive:true,models:true,mcp:true,skills:true,returnToReader:true});
  report.passed=true;
  console.log('Frontend layout: '+report.views.length+' real theme/viewport views, navigation, drafts/attachments, queued receipt, notice/SSE and reduced motion passed.');
}catch(error){
  report.passed=false;report.failure=error.stack||String(error);
  if(page)await screenshot('failure').catch(screenshotError=>{report.screenshotError=String(screenshotError)});
  throw error;
}finally{
  fs.writeFileSync(path.join(output,'frontend-layout-browser.json'),JSON.stringify(report,null,2));
  await browser.close();
}
