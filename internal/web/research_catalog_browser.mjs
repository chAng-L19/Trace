// Server-only actual Store -> HTTP -> application UI, fixed headed browser.
import assert from 'node:assert/strict';
import {existsSync,readFileSync,writeFileSync,mkdirSync} from 'node:fs';
import {dirname,join} from 'node:path';
import {createRequire} from 'node:module';
import {pathToFileURL} from 'node:url';
const {base,ids:[run],output,sqlite}=JSON.parse(process.env.TRACE_P0_FIXTURE);
assert.ok(process.env.DISPLAY&&existsSync(process.env.CLOAKBROWSER_BINARY_PATH));
const entry=createRequire(import.meta.url).resolve(process.env.TRACE_CLOAKBROWSER_NODE_MODULE);
let dir=dirname(entry),version;
while(dir!==dirname(dir)){
  const file=join(dir,'package.json');
  if(existsSync(file)){const pkg=JSON.parse(readFileSync(file));if(pkg.name==='cloakbrowser'){version=pkg.version;break}}
  dir=dirname(dir);
}
assert.equal(version,'0.6.4');
const {launch}=await import(pathToFileURL(entry));
const browser=await launch({headless:false,args:['--no-sandbox','--window-size=1440,1000']});
mkdirSync(output,{recursive:true});
const report={sdk:version,headed:true,sqlite,scope:'persisted catalog fixture -> real API/application UI; no autonomous worker or verification-quality claim',checks:[],screenshots:[],writes:[]};
const frame=page=>page.evaluate(()=>new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(resolve))));
let page;
try{
  page=await browser.newPage({viewport:{width:1440,height:1000}});
  page.on('request',req=>{if(req.url().startsWith(base+'/api/runs/')&&!['GET','HEAD'].includes(req.method()))report.writes.push({method:req.method(),path:new URL(req.url()).pathname})});
  await page.goto(`${base}/#history/${run}`);
  await page.locator('#task-tab-assets').click();
  await page.locator('[data-research-workbench]').waitFor();
  const workbench=page.locator('[data-research-workbench]'),assetsPanel=page.locator('#research-panel-assets'),findingsPanel=page.locator('#research-panel-findings');
  const assets=assetsPanel.locator('[data-research-catalog="assets"]'),findings=findingsPanel.locator('[data-research-catalog="findings"]');
  assert.equal(await page.locator('[data-research-tab][aria-selected=true]').getAttribute('data-research-tab'),'findings');
  assert.equal(await findingsPanel.isVisible(),true);assert.equal(await assetsPanel.isVisible(),false);
  assert.equal(await page.locator('.exploration-view:visible').count(),0,'opening the task research view shows the selected records before either graph');
  const firstFinding=await findings.locator('[data-research-row]:visible').first().boundingBox();assert.ok(firstFinding.y<660,'the selected findings table starts in the initial viewport');
  await page.screenshot({path:join(output,'research-findings-first-screen-1440.png'),fullPage:true});
  report.checks.push('task-level research navigation opens the compact findings view before either graph');
  await page.locator('[data-research-tab="assets"]').click();
  assert.equal(await assets.locator('[data-research-row]').count(),3);
  assert.equal(await findings.locator('[data-research-row]').count(),2);
  await page.locator('#research-assets-kind').selectOption('host');
  assert.equal(await assets.locator('[data-research-row]:visible').count(),1);
  await page.locator('#research-assets-search').fill('no-match');
  assert.equal(await assets.locator('[data-research-row]:visible').count(),0);
  assert.equal(await assets.locator('[data-research-empty]').isVisible(),true);
  await page.locator('#research-assets-search').fill('');
  await page.locator('#research-assets-kind').selectOption('');
  await page.locator('#research-assets-scope').selectOption('excluded');
  assert.equal(await assets.locator('[data-research-row]:visible').count(),1);
  assert.match(await assets.locator('[data-research-row]:visible').innerText(),/notes\.txt/);
  await page.locator('#research-assets-scope').selectOption('');
  await page.locator('[data-research-tab="findings"]').click();
  assert.equal(await assetsPanel.isVisible(),false);assert.equal(await findingsPanel.isVisible(),true);
  await page.locator('#research-findings-severity').selectOption('high');
  assert.equal(await findings.locator('[data-research-row]:visible').count(),1);
  assert.match(await findings.locator('[data-research-row]:visible').innerText(),/来源失效/,'API recomputes intentionally unpinned finding sources as invalid');
  assert.match(await findings.locator('[data-research-row]:visible').innerText(),/待处置/,'source failure does not rewrite triage');
  await page.locator('[data-research-tab="assets"]').click();
  assert.equal(await page.locator('#research-assets-kind').inputValue(),'');assert.equal(await page.locator('#research-assets-scope').inputValue(),'');
  assert.equal(await assets.locator('[data-research-row]:visible').count(),3,'asset filters remain independent from finding filters on tab return');
  await page.locator('#research-assets-kind').selectOption('host');await page.locator('#research-assets-scope').selectOption('excluded');
  await page.locator('[data-research-tab="findings"]').click();
  await page.locator('#task-tab-activity').click();await workbench.waitFor({state:'detached'});
  await page.locator('#task-tab-assets').click();
  await assets.locator('[data-action="asset-detail"][data-id="host-a"]').waitFor({state:'attached'});
  assert.equal(await page.locator('[data-research-tab][aria-selected=true]').getAttribute('data-research-tab'),'findings','research tab survives an actual outer-tab remount');
  assert.equal(await findings.locator('[data-research-row]:visible').count(),1,'preserved filter and rows agree after repaint');
  await page.locator('#research-findings-severity').selectOption('');
  report.checks.push('separate task views, independent severity/type/scope searches and cross-view repaint');
  await page.locator('[data-research-tab="assets"]').click();
  assert.equal(await page.locator('#research-assets-kind').inputValue(),'host');
  assert.equal(await page.locator('#research-assets-scope').inputValue(),'excluded');
  assert.equal(await assets.locator('[data-research-row]:visible').count(),0,'the independent host + excluded filters keep their zero-match result after remount');
  assert.equal(await assets.locator('[data-research-empty]').isVisible(),true);
  await page.locator('#research-assets-kind').selectOption('');await page.locator('#research-assets-scope').selectOption('');
  assert.equal(await assets.locator('[data-research-row]:visible').count(),3);
  await assets.locator('[data-action="asset-detail"][data-id="host-a"]').click();
  assert.match(await page.locator('#dialog-content').innerText(),/catalog\.example/);
  await page.locator('#dialog-content [data-action="asset-edit"]').click();
  assert.equal(await page.locator('[data-research-tab][aria-selected=true]').getAttribute('data-research-tab'),'assets','editing an asset from its record detail opens the original asset editor view');
  assert.equal(await page.locator('#asset-editor').evaluate(element=>element.open),true);
  assert.equal(await page.locator('#asset-value').inputValue(),'catalog.example');
  await page.locator('#asset-editor > summary').click();
  assert.equal(await page.locator('#asset-form').isVisible(),false);
  await assets.locator('[data-action="exploration-detail"][data-id="asset:host-a"]').click();
  assert.match(await page.locator('#dialog-content').innerText(),/catalog\.example/);
  assert.match(await page.locator('#dialog-content').innerText(),/范围内/,'graph detail uses the same omitted-scope contract as the asset catalog');
  assert.match(await page.locator('#dialog-content').innerText(),/关联|引用/);
  await page.keyboard.press('Escape');
  await page.locator('[data-research-tab="findings"]').click();
  await findings.locator('[data-action="exploration-detail"][data-id="finding:finding-a"]').click();
  assert.match(await page.locator('#dialog-content').innerText(),/Fixture mapping/);
  assert.match(await page.locator('#dialog-content').innerText(),/来源失效/);
  await page.keyboard.press('Escape');
  await page.locator('[data-research-tab="assets"]').click();
  await assets.locator('[data-action="exploration-detail"][data-id="asset:file-b"]').click();
  assert.match(await page.locator('#dialog-content').innerText(),/范围外/,'explicit excluded scope is not defaulted away');
  await page.keyboard.press('Escape');
  report.checks.push('catalog asset/finding opens actual stored graph and detail records');
  await page.locator('[data-research-tab="exploration"]').click();
  const graph=page.locator('#research-panel-exploration .exploration-view');assert.equal(await graph.isVisible(),true);
  // Current catalogs must not borrow the older graph snapshot during replay.
  await graph.locator('[data-action="replay-open"]').click();
  await page.locator('#replay-position').waitFor();
  await page.locator('#replay-position').focus();await page.keyboard.press('Home');await frame(page);
  const cutoff=await page.evaluate(async()=>{const {state}=await import('/app.js');return state.replaySequence});
  for(const id of ['asset:host-a','finding:finding-a']){
    await page.locator(`[data-research-tab="${id.startsWith('asset:')?'assets':'findings'}"]`).click();
    await page.locator(`#research-panel-${id.startsWith('asset:')?'assets':'findings'} [data-research-catalog] [data-action="exploration-detail"][data-id="${id}"]`).click();
    assert.match(await page.locator('#dialog-content').innerText(),id.startsWith('asset:')?/catalog\.example/:/Fixture mapping/);
    if(id==='asset:host-a'){
      const related=page.locator('#dialog-content details').filter({has:page.locator('.exploration-relations')});
      await related.locator(':scope > summary').click();
      await related.locator('[data-action="exploration-detail"][data-id="evidence:catalog-observation"]').click();
      await page.locator('#dialog-content summary').filter({hasText:'来源与完整原文'}).click();
      assert.match(await page.locator('#dialog-content').innerText(),/Stored catalog observation/,'second-hop current reference must not fall back to historical graph');
    }
    await page.keyboard.press('Escape');
  }
  assert.equal(await page.evaluate(async()=>{const {state}=await import('/app.js');return state.replaySequence}),cutoff,'current catalog reading does not change historical graph cutoff');
  await page.locator('[data-research-tab="assets"]').click();
  await assets.locator('[data-action="exploration-detail"][data-id="asset:host-a"]').click();
  const expandCurrent=page.locator('#dialog-content [data-command="expand"]');
  assert.equal(await expandCurrent.getAttribute('data-current'),'true','catalog expansion explicitly identifies the current snapshot');
  await expandCurrent.click();
  assert.equal(await page.locator('#detail-dialog').evaluate(dialog=>dialog.open),false);
  assert.equal(await page.locator('[data-research-tab][aria-selected=true]').getAttribute('data-research-tab'),'exploration');
  assert.equal(await graph.isVisible(),true,'detail expansion reveals the graph rather than expanding a hidden panel');
  assert.equal(await page.evaluate(async()=>{const {state}=await import('/app.js');return state.replaySequence}),undefined,'explicit current expansion leaves historical replay');
  assert.equal(await graph.locator('#replay-position').count(),0);
  assert.equal(await graph.locator('[data-action="exploration-detail"][data-id="asset:host-a"]').isVisible(),true,'the current asset is expanded in the current graph');
  report.checks.push('current catalog reading and second-hop preserve the cutoff until explicit expansion opens the current graph');
  await graph.locator('[data-command="kind"][data-kind=""]').click();
  const lines=await graph.evaluate(root=>[...root.querySelectorAll('.exploration-edge[data-edge-kind]')].map(el=>{
    const line=el.querySelector('.edge-line'),marker=line?.getAttribute('marker-end'),id=marker?.match(/#([^)]*)/)?.[1];
    return {kind:el.dataset.edgeKind,stroke:line?getComputedStyle(line).stroke:null,marker:id?getComputedStyle(document.getElementById(id).querySelector('path')).fill:null,relation:el.dataset.relation};
  }));
  assert.ok(lines.length>0,'semantic relation markers are rendered');
  const palette={spawns:'rgb(16, 185, 129)',derived_from:'rgb(99, 102, 241)',yields:'rgb(245, 158, 11)',proves:'rgb(239, 68, 68)',unknown:'rgb(148, 163, 184)'};
  for(const kind of ['spawns','derived_from','yields','proves'])assert.ok(lines.some(edge=>edge.kind===kind),'real fixture includes relation '+kind);
  for(const edge of lines){assert.equal(edge.stroke,palette[edge.kind],edge.relation);assert.equal(edge.marker,edge.stroke,'arrow and path share semantic color')}
  report.colors=lines;
  const first=graph.locator('.exploration-edge[data-edge-kind]').first();await first.focus();await page.keyboard.press('Enter');
  assert.equal(await first.getAttribute('aria-pressed'),'true');
  const selectedColor=await first.locator('.edge-line').evaluate(el=>getComputedStyle(el).stroke);
  assert.equal(selectedColor,lines[0].stroke,'keyboard highlight does not replace semantic color');
  await graph.locator('[data-command="clear"]').click();
  report.checks.push('semantic color/arrow consistency and keyboard chain highlighting');
  await graph.locator('[data-command="actual"]').click();
  const explorationScroll=await graph.locator('.exploration-canvas').evaluate(canvas=>{
    canvas.style.width='420px';canvas.style.height='180px';canvas.scrollLeft=80;canvas.scrollTop=55;
    canvas.dispatchEvent(new Event('scroll'));return {left:canvas.scrollLeft,top:canvas.scrollTop};
  });
  assert.ok(explorationScroll.left>0&&explorationScroll.top>0,'fixture exercises real exploration overflow on both axes');
  await frame(page);
  await page.locator('[data-research-tab="assets"]').click();
  await page.locator('#task-tab-activity').click();await workbench.waitFor({state:'detached'});
  await page.locator('#task-tab-assets').click();
  await assets.locator('[data-action="asset-detail"][data-id="host-a"]').waitFor({state:'attached'});
  assert.equal(await page.locator('[data-research-tab][aria-selected=true]').getAttribute('data-research-tab'),'assets');
  assert.equal(await graph.isVisible(),false,'the recreated exploration canvas starts hidden');
  await page.locator('[data-research-tab="exploration"]').click();await frame(page);
  assert.deepEqual(await graph.locator('.exploration-canvas').evaluate(canvas=>({left:canvas.scrollLeft,top:canvas.scrollTop})),explorationScroll,'first visible mount restores graph scroll after an initially hidden remount');
  report.checks.push('hidden exploration mount defers initialization and preserves both scroll axes');
  await page.locator('[data-research-tab="coverage"]').click();
  const coveragePanel=page.locator('#research-panel-coverage'),coverageGraph=coveragePanel.locator('.graph-section');
  assert.equal(await coverageGraph.isVisible(),true);
  const coverageCanvas=coverageGraph.locator('.graph-shell');
  const coverageViewportRule=await page.evaluate(()=>{
    const sheet=[...document.styleSheets].find(sheet=>sheet.href?.endsWith('/research-catalog.css')),index=sheet.cssRules.length;
    sheet.insertRule('#research-panel-coverage .graph-shell{width:420px;height:80px}',index);return index;
  });
  const coverageA=await coverageCanvas.evaluate(canvas=>{
    canvas.scrollLeft=35;canvas.scrollTop=25;
    canvas.dispatchEvent(new Event('scroll'));return {left:canvas.scrollLeft,top:canvas.scrollTop};
  });
  assert.ok(coverageA.left>0&&coverageA.top>0,'fixture exercises real coverage overflow on both axes');
  await page.locator('[data-research-tab="findings"]').click();await page.locator('[data-research-tab="coverage"]').click();
  assert.deepEqual(await coverageCanvas.evaluate(canvas=>({left:canvas.scrollLeft,top:canvas.scrollTop})),coverageA);
  const coverageB=await coverageCanvas.evaluate(canvas=>{
    canvas.scrollLeft=75;canvas.scrollTop=50;canvas.dispatchEvent(new Event('scroll'));return {left:canvas.scrollLeft,top:canvas.scrollTop};
  });
  assert.notDeepEqual(coverageB,coverageA);
  await page.locator('[data-research-tab="coverage"]').click();
  assert.deepEqual(await coverageCanvas.evaluate(canvas=>({left:canvas.scrollLeft,top:canvas.scrollTop})),coverageB,'clicking the active coverage tab does not replay stale scroll A');
  await page.locator('#graph-filter').selectOption('observed');await frame(page);
  assert.deepEqual(await coverageCanvas.evaluate(canvas=>({left:canvas.scrollLeft,top:canvas.scrollTop})),coverageB,'coverage filter repaint preserves the latest scroll B');
  await page.locator('#graph-search').fill('notes.txt');
  assert.equal(await page.locator('#graph-match-count').innerText(),'匹配 1 个节点');
  await page.locator('[data-research-tab="exploration"]').click();
  await page.locator('[data-research-tab="coverage"]').click();
  assert.equal(await page.locator('#graph-search').inputValue(),'notes.txt','coverage node search survives view remounts');
  assert.equal(await page.locator('#graph-match-count').innerText(),'匹配 1 个节点');
  await page.locator('[data-research-tab="exploration"]').click();
  report.checks.push('asset coverage remains a separate on-demand graph with its own restored node filter');
  await page.evaluate(index=>[...document.styleSheets].find(sheet=>sheet.href?.endsWith('/research-catalog.css')).deleteRule(index),coverageViewportRule);
  await page.locator('[data-research-tab="coverage"]').click();
  await coverageGraph.locator('[data-action="asset-detail"][data-id="host-a"]').click();
  await page.locator('#dialog-content [data-action="asset-edit"]').click();
  assert.equal(await page.locator('[data-research-tab][aria-selected=true]').getAttribute('data-research-tab'),'assets','editing a coverage node switches to the asset panel');
  assert.equal(await page.locator('#asset-value').inputValue(),'catalog.example');
  assert.equal(await page.locator('#asset-form').isVisible(),true);
  await page.locator('#asset-editor > summary').click();
  await page.locator('[data-research-tab="exploration"]').click();
  for(const width of [1440,390]){
    await page.setViewportSize({width,height:1000});
    for(const theme of ['paper','white','black']){
      await page.locator('#theme-select').selectOption(theme);await frame(page);
      const dimensions=await page.evaluate(()=>({width:innerWidth,scroll:document.documentElement.scrollWidth}));
      assert.ok(dimensions.scroll<=dimensions.width+1,`no page horizontal overflow ${JSON.stringify({width,theme,...dimensions})}`);
      await page.locator('[data-research-tab="coverage"]').click();
      const labels=await page.locator('#research-panel-coverage .graph-section').evaluate(root=>{
        const from=root.querySelector('[data-action="asset-detail"][data-id="host-a"] .node-box').getBoundingClientRect();
        const to=root.querySelector('[data-action="asset-detail"][data-id="file-b"] .node-box').getBoundingClientRect();
        return [...root.querySelectorAll('[data-from="host-a"][data-to="file-b"] text')].map(text=>{
          const rect=text.getBoundingClientRect();return {text:text.textContent,left:rect.left,right:rect.right,fromRight:from.right,toLeft:to.left};
        });
      });
      assert.equal(labels.length,2,'both parent and registered relation labels are present');
      for(const bounds of labels)assert.ok(bounds.left>=bounds.fromRight&&bounds.right<=bounds.toLeft,`compact label does not overlap endpoint cards ${JSON.stringify({width,theme,...bounds})}`);
      (report.compactLabels??=[]).push({width,theme,labels});
      await page.locator('[data-research-tab="exploration"]').click();await frame(page);
      const filename=`research-${theme}-${width}.png`;await page.screenshot({path:join(output,filename),fullPage:true});report.screenshots.push(filename);
      if(theme==='paper'&&width===1440)for(const [name,section] of [['findings',findingsPanel],['assets',assetsPanel],['exploration',page.locator('#research-panel-exploration')],['coverage',coveragePanel]]){
        await page.locator(`[data-research-tab="${name}"]`).click();await frame(page);
        const file=`research-${name}-1440.png`;await section.screenshot({path:join(output,file)});report.screenshots.push(file);
      }
      if(theme==='paper'&&width===1440){await page.locator('[data-research-tab="exploration"]').click();await frame(page)}
    }
  }
  await page.emulateMedia({reducedMotion:'reduce'});
  await page.locator('[data-research-tab="exploration"]').click();
  const animations=await graph.locator('.edge-line').evaluateAll(els=>els.map(el=>getComputedStyle(el).animationName));
  assert.ok(animations.every(value=>value==='none'),'reduced-motion disables graph line animation');
  assert.deepEqual(report.writes,[],'catalogs and graph exploration stay read-only');
  report.checks.push('paper/white/black at desktop and 390px, reduced motion, no run mutations');
  report.result='PASS';
}catch(error){report.result='FAIL';report.error=String(error);if(page)await page.screenshot({path:join(output,'research-failure.png'),fullPage:true}).catch(()=>{});throw error}
finally{writeFileSync(join(output,'research-catalog-browser.json'),JSON.stringify(report,null,2));await browser.close();console.log(JSON.stringify(report))}
