import {esc,json} from './ui.js';
import {mcpForm,toolIndex} from './workforms.js';
import {settingsFields} from './settings-loader.js';
import {localToolsCatalog,integrationCatalogSearch,catalogTools} from './local-tools.js';
import {providerProbeControls} from './provider-probe.js';
import {sourceLinks,integrationActions,integrationImport,integrationFeedback} from './integrations.js';
import {reconSettings,readReconSettings} from './recon-settings.js';
import {modelSettings,readModelSettings,namedProviderEditors,providerConnectionFields,providerCapabilitySettings,providerRows} from './model-settings.js';
import {providerProfiles,providerEditorSelection,activeProvider} from './provider-profiles.js';
const field=(id,label,value,type='text')=>`<label>${label}<input id="${id}" type="${type}" value="${esc(value)}" data-config-base="${esc(value)}" autocomplete="off" ${['url','password'].includes(type)?'spellcheck="false" autocapitalize="none"':''}></label>`;
export function settings(s){
  const resources=settingsFields(s.settingTab).map(field=>s.settingsResources?.[field]),error=s.settingsResources?resources.map(item=>item?.error).filter(Boolean).join('；'):s.settingsError,loading=resources.some(item=>item?.loading);
  if(!s.config)return `<div class="empty" role="status"><strong>${loading?'正在读取配置…':'配置尚未加载'}</strong>${esc(error||'读取服务配置后继续。')}<div class="buttons section-gap"><button data-action="reload-settings">重新加载配置</button></div></div>`;
  if(s.settingsResources&&resources.some(item=>!item?.available))return `<div class="empty" role="status"><strong>${error?'设置资源读取失败':'正在读取本页设置…'}</strong>${esc(error||'未保存草稿会保留。')}<div class="buttons section-gap"><button data-action="reload-settings">重试加载</button></div></div>`;
  let body='';const c=s.config,isTools=['tools','local'].includes(s.settingTab);
  if(s.settingTab==='provider')return `<div class="provider-settings-page">${error?`<div class="inline-error">${esc(error)} <button type="button" data-action="reload-settings">重试加载</button></div>`:''}<form id="config-form" data-config-revision="${esc(c.revision||'')}">${providerSettings(c,s.providerEditor)}</form></div>`;
  if(isTools){const local=s.settingTab==='local',key=local?'local_tools':'mcp',id=local?'local-json':'mcp-json';body=`<section class="config-section"><label>${local?'本地工具 Manifest':'MCP 连接配置'}（JSON 数组）<textarea id="${id}" data-config-base="${json(c[key]||[])}" class="editor" spellcheck="false">${json(c[key]||[])}</textarea></label><p class="note">${local?'每项使用 name / command / args / input_schema；argv 参数作为独立 token 传入。':'stdio 使用 command / args；HTTP 使用 url / headers。保存时实际连接并读取目录，错误保留原配置。'}</p></section>`}
  if(s.settingTab==='skills')body=`<section class="config-section"><div class="section-label">01 / SKILL DISCOVERY <span>Metadata first · body on demand</span></div><label>Skill 根目录，每行一个服务端绝对路径<textarea id="skill-paths" data-config-base="${esc((c.skill_paths||[]).join('\n'))}" spellcheck="false">${esc((c.skill_paths||[]).join('\n'))}</textarea></label><p class="note">路径位于 Trace 服务所在机器，不是当前浏览器所在电脑。读取目录中的 SKILL.md 元数据；模型通过 read_skill 按需读取正文。保存会重新发现 Skill；同名时按目录顺序保留首个，路径错误会提示。</p></section>`;
  const searchData=(search,source)=>`data-tool-search="${esc(search)}" data-tool-source="${esc(source)}"`;
  const external=isTools?toolIndex(catalogTools(c,s.tools)).external:[];
  const selected=s.snap?.run.tool_selection?.ids;
  const chooseTools=isTools?`<details id="run-tool-selection" class="config-section"><summary>当前运行接口选择 · ${s.snap?esc(s.snap.run.goal.slice(0,50)):'未选择运行'} · ${selected===undefined?'自动目录':`已指定 ${selected.length} 个接口`}</summary>${s.snap?`<label>目标运行<select id="run-selector" data-ephemeral="true">${s.runs.map(r=>`<option value="${esc(r.id)}" ${r.id===s.selected?'selected':''}>${esc(r.id.slice(0,12))} / ${esc(r.goal.slice(0,60))}</option>`).join('')}</select></label><p class="note">当前选择：${selected===undefined?'自动目录（超过上下文预算时转为按需加载）':selected.length?`已指定 ${selected.length} 个接口`:'无外部 schema；内置工具搜索仍可用'}。保存后从下一次模型请求生效，恢复与分支保留选择。</p><div class="tool-filter toolbar"><label>搜索待选接口<input id="tool-filter" type="search" placeholder="名称、用途、接口 ID…"></label><label>来源<select id="tool-source"><option value="">全部来源</option>${[...new Set(external.map(({t})=>t.server_name||t.adapter))].map(name=>`<option value="${esc(name)}">${esc(name)}</option>`).join('')}</select></label><span id="tool-match-count" class="note" role="status"></span></div><form id="tool-selection-form" data-adapter="catalog"><details open><summary>调整接口选择 / ${external.length} 个目录接口</summary><div class="tool-list" data-tool-list data-scroll="tools">${external.map(({t,search,source})=>`<label class="tool-card checkbox-label" ${searchData(search,source)}><input type="checkbox" id="select-${esc(t.definition.function.name)}" data-tool-id="${esc(t.definition.function.name)}" ${selected===undefined||selected.includes(t.definition.function.name)?'checked':''}><span>${esc(t.local_name||t.remote_name||t.definition.function.name)}<small class="mono">${esc(t.definition.function.name)}</small></span></label>`).join('')||'<p class="note">当前没有外部接入工具。</p>'}</div></details><div class="buttons section-gap"><button class="primary">保存所选接口</button><button type="button" data-action="clear-tools">清空接口选择</button></div></form>`:'<p class="note">创建或选择运行后，可为该运行指定工具 schema。</p>'}</details>`:'';
  const catalog=s.settingTab==='skills'?`<label class="section-gap">搜索技能<input id="skill-filter" type="search" placeholder="名称、用途、GitHub 或路径…"></label><p id="skill-match-count" class="note" role="status"></p><div class="section-label">已发现技能 <span>${s.skills.length} 项</span></div><div class="skill-list" data-tool-list data-scroll="tools">${s.skills.map(t=>`<article data-skill-search="${esc([t.name,t.description,t.path,t.local_path,t.github_url].join(' ').toLowerCase())}" class="skill-row"><button class="skill-title" data-action="skill-detail" data-name="${esc(t.name)}"><h3>${esc(t.name)}</h3><p>${esc(t.description||'暂无技能简介；打开详情查看 SKILL.md。')}</p></button><label class="availability-switch"><input type="checkbox" role="switch" data-switch data-action="skill-toggle" data-name="${esc(t.name)}" data-disabled="${!!t.disabled}" ${t.disabled?'':'checked'} aria-label="${esc(t.name)} 模型可用"><span>模型可用</span></label>${sourceLinks(t,'skill')}${integrationActions(t,'skill',t.name)}</article>`).join('')||`<div class="empty">${c.skill_paths?.length?'当前目录未发现技能；检查服务端目录中的 SKILL.md 后重新保存根目录以发现技能。':'尚未配置 Skill；从 GitHub 导入，或展开“管理 Skill 根目录”接入服务端路径。'}</div>`}</div>`:'';
  return `<div class="narrow">${isTools?`<p class="note">MCP 管理：MCP 服务及 Lightpanda、CloakBrowser 浏览器扩展。卡片注明实际接入方式。</p>`:''}${s.extensionFeedback?`<p class="${s.extensionFeedback.error?'inline-error':'note'}" role="status">${esc(s.extensionFeedback.message)}</p>`:''}${error?`<div class="inline-error">${esc(error)} <button type="button" data-action="reload-settings">重试加载</button></div>`:''}${isTools?integrationCatalogSearch()+mcpForm(c,s.tools,s.mcpStatuses)+localToolsCatalog(c,s.tools):''}${chooseTools}${catalog}${isTools?integrationFeedback(s):s.settingTab==='skills'?integrationFeedback(s)+integrationImport('skill'):''}<form id="config-form" data-config-revision="${esc(c.revision||'')}">${isTools?'<details id="advanced-tool-config"><summary>高级：批量编辑本页 JSON</summary>':s.settingTab==='skills'?'<details id="skill-root-config" class="section-gap"><summary>管理 Skill 根目录</summary>':''}${body}<div class="toolbar"><p class="note">${s.settingTab==='provider'?'仅修改模型连接或默认选择可直接保存；混合修改提示词、上下文、数据源等仍需先暂停主任务和 Worker。':'配置更新需先暂停正在执行的主任务和 Worker。'}</p><div class="buttons"><button type="button" data-action="reload-settings">重新读取</button><button type="button" data-action="discard-config">丢弃本页草稿</button><button class="primary" type="submit">保存配置 →</button></div></div>${isTools||s.settingTab==='skills'?'</details>':''}</form></div>`;
}
export function readConfigForm(config,tab){
  const c=structuredClone(config),v=id=>document.getElementById(id).value;
  const edited=id=>{const el=document.getElementById(id);return el&&(el.dataset?.configBase===undefined||el.value!==el.dataset.configBase)};
  if(tab==='provider'){
    c.provider={...c.provider};
    for(const [id,key] of [['provider-url','url'],['provider-model','model'],['provider-key','api_key']])if(edited(id))c.provider[key]=v(id);
    const image=document.getElementById('provider-image-input');if(image&&String(image.checked)!==(image.dataset?.configChecked??String(!!c.provider.image_input)))c.provider.image_input=!!image.checked;
    if(edited('prompt-path'))c.prompt_path=v('prompt-path');
    for(const [id,key] of [['context-window','window_tokens'],['model-window','model_max_tokens'],['context-reserve','output_reserve'],['compaction-mode','compaction_mode']])if(edited(id))c.context={...c.context,[key]:key==='compaction_mode'?v(id):Number(v(id))};
  }
  if(tab==='provider'&&edited('role-models'))c.role_models=readObject(v('role-models'),'角色默认模型');
  if(tab==='provider'&&edited('named-providers'))c.providers=readObject(v('named-providers'),'命名 Provider');
  if(tab==='provider'&&edited('provider-reasoning'))c.provider.reasoning_efforts=readArray(v('provider-reasoning'),'支持的 reasoning effort');
  if(['tools','local'].includes(tab)){const id=tab==='tools'?'mcp-json':'local-json';if(document.getElementById(id).dataset?.configConflict==='true')throw new Error('配置已更新，草稿保留。请重新读取并对比后重填或丢弃草稿。');c[tab==='tools'?'mcp':'local_tools']=readArray(v(id),tab==='tools'?'MCP 连接配置':'本地工具 Manifest')}
  if(tab==='provider'&&edited('provider-model-capabilities'))c.provider.model_capabilities=readObject(v('provider-model-capabilities'),'逐模型能力');
  if(tab==='provider'&&['cost-currency','cost-pool','cost-rates'].some(edited)){
    c.costs={...c.costs};if(edited('cost-currency'))c.costs.currency=v('cost-currency').trim();if(edited('cost-pool'))c.costs.pool_limit=v('cost-pool').trim();if(edited('cost-rates'))c.costs.rates=readArray(v('cost-rates'),'模型价格');
  }
  if(tab==='skills')c.skill_paths=v('skill-paths').split('\n').map(s=>s.trim()).filter(Boolean);
  return tab==='provider'?readReconSettings(document.getElementById('model-default-efforts')?readModelSettings(c):c):c;
}
function providerSettings(c,selection){
  const active=activeProvider(c),rows=providerRows(c);
  const current=providerEditorSelection(c,selection),selected=current==='default'||rows.some(row=>row[2]===current)?current:providerEditorSelection(c);
  const isDefault=selected===providerEditorSelection(c);
  return `<div class="provider-page-intro">
    <div><p class="eyebrow">新运行的默认模型</p><p class="provider-current-model">${esc(active.provider?.url?active.provider.model:'Mock · 本地验证')} <small>${esc(active.name)}</small></p></div>
    <p class="provider-binding-note">已有运行保留原模型绑定，单独指定的角色不跟随默认切换。<br>更新密钥后，已有运行暂停再恢复时读取新密钥。</p>
  </div>
  <input type="hidden" id="provider-editor-selection" data-ephemeral="true" value="${esc(selected)}">
  <div class="provider-settings-layout">${providerProfiles(c,selected)}<section class="provider-editor">
    <section id="provider-panel-default" class="provider-editor-fields" data-profile-panel="default" ${selected==='default'?'':'hidden'}>
      <div class="provider-editor-heading"><div><p class="eyebrow">基础连接</p><h2>default</h2></div><span class="provider-editor-state">${active.name==='default'?'当前默认':'已保存'}</span></div>
      ${providerConnectionFields(c.provider)}${providerCapabilitySettings(c)}
    </section>${namedProviderEditors(c,selected)}${providerProbeControls}
    <div class="provider-save-bar"><p data-form-feedback="true" role="status" aria-live="polite">保存本页全部修改，不自动切换默认模型。</p>
      <div class="buttons"><button type="button" data-action="discard-config">丢弃本页草稿</button><button type="submit" id="provider-save" class="primary">保存配置</button><button type="submit" id="provider-save-apply" data-config-activate="true" ${isDefault?'hidden':''}>保存并设为默认</button></div>
    </div>
  </section></div><details id="provider-additional-config" class="provider-additional-config"><summary>更多设置 <span>角色模型、数据源、上下文与费用</span></summary><p class="note">下列改动与本页草稿一同保存。提示词、上下文、数据源等配置需先暂停主任务和 Worker。</p>${modelSettings(c)}<details id="provider-recon-config" class="config-section"><summary>信息收集数据源</summary>${reconSettings(c,false)}</details>
    <details id="role-model-config" class="config-section"><summary>高级：角色 / Provider JSON</summary><p class="note">仅在创建 Run / Worker 时固定模型；恢复不会应用新默认。provider 使用 default 或下方命名 Provider。reasoning_effort 仅接受该 Provider 配置模型声明支持的值。未配置角色沿用默认 Provider；更换 endpoint 或能力会阻止旧 Run 恢复。</p><label>角色默认（JSON 对象）<textarea id="role-models" data-config-base="${json(c.role_models||{})}" class="editor" spellcheck="false">${json(c.role_models||{})}</textarea></label><p class="note">例如 {"orchestrator":{"provider":"default","model":"model-name"},"worker":{"provider":"fast","model":"fast-model","reasoning_effort":"low"}}。不执行自动难度路由。</p><label>命名 Provider（JSON 对象）<textarea id="named-providers" data-config-base="${json(c.providers||{})}" class="editor" spellcheck="false">${json(c.providers||{})}</textarea></label><p class="note">每个名称映射 url / model / api_key / image_input / reasoning_efforts。default 为保留名。密钥保留 [stored secret] 沿用原值。</p><label>默认 Provider 当前模型支持的 reasoning effort（JSON 数组）<textarea id="provider-reasoning" data-config-base="${json(c.provider.reasoning_efforts||[])}" spellcheck="false">${json(c.provider.reasoning_efforts||[])}</textarea></label></details>
    <details id="provider-capabilities-config" class="config-section"><summary>逐模型能力声明</summary><label>默认 Provider 的 model_capabilities（JSON 对象）<textarea id="provider-model-capabilities" data-config-base="${json(c.provider.model_capabilities||{})}" class="editor" spellcheck="false">${json(c.provider.model_capabilities||{})}</textarea></label><p class="note">例如 {"old-model":{"image_input":true,"reasoning_efforts":["low"]}}。变更默认 model 后，应显式保留旧模型能力以恢复既有 Run；删除或撤销能力会拒绝依赖它的恢复。命名 Provider 使用各自的 model_capabilities；该声明优先于默认能力字段。未知模型不继承其他模型的视觉或 reasoning 支持。</p></details>
    <details id="provider-advanced-config" class="config-section"><summary>高级：上下文窗口与运行提示词</summary>
    <div class="section-label section-gap">02 / CONTEXT WINDOW <span>历史保留 · 请求按窗口投影</span></div>
    <div class="form-row">${field('context-window','上下文窗口',c.context.window_tokens||250000,'number')}${field('model-window','模型实际最大窗口（0=未指定）',c.context.model_max_tokens||0,'number')}${field('context-reserve','输出预留',c.context.output_reserve||16384,'number')}</div>
    <label>上下文压缩<select id="compaction-mode" data-config-base="${esc(c.context.compaction_mode||'semantic')}"><option value="semantic" ${c.context.compaction_mode==='semantic'?'selected':''}>语义摘要 + 窗口投影</option><option value="projection" ${c.context.compaction_mode==='projection'?'selected':''}>仅窗口投影</option></select></label>
    <p class="note">默认 250,000；模型最大窗口可设为实际规格。压缩只影响模型请求，原始对话、证据与工具产物保留。</p>
    ${field('prompt-path','运行提示词路径（服务端路径，可留空）',c.prompt_path||'')}
    <p class="note">留空使用内置运行提示词；路径按 Trace 服务所在机器解析。</p></details>
    <details id="cost-config" class="config-section"><summary>模型价格与费用池</summary><p class="note">按实际返回的 token 和请求创建时固定的价格估算费用，不是供应商账单。未设置价格或缺失 usage 时保持未知；更新价格不回算旧请求。</p><div class="form-row">${field('cost-currency','币种（未配置时留空）',c.costs?.currency||'')}${field('cost-pool','费用池参考额度（可选，不是执行硬限）',c.costs?.pool_limit||'')}</div><label>价格 JSON 数组<textarea id="cost-rates" data-config-base="${json(c.costs?.rates||[])}" class="editor" spellcheck="false">${json(c.costs?.rates||[])}</textarea></label><p class="note">每项需 model、input_per_million、output_per_million、currency、source、effective_at；金额使用十进制字符串，source 写明实际价格来源，effective_at 使用 ISO 8601 时间。provider_id 可选，用于区分同名模型的服务来源。[] 表示尚未配置价格，未定价响应不记为免费。</p></details><div class="buttons"><button type="button" data-action="reload-settings">重新读取</button><button type="submit">保存本页全部配置</button></div></details>`;
}
function readArray(value,label){
  let result;
  try{result=JSON.parse(value)}catch{throw new Error(`${label}不是有效 JSON，请检查括号、逗号和引号。`)}
  if(!Array.isArray(result))throw new Error(`${label}应为 JSON 数组，使用 [] 表示空目录。`);
  return result;
}
function readObject(value,label){
  let result;
  try{result=JSON.parse(value)}catch{throw new Error(`${label}不是有效 JSON。`)}
  if(!result||typeof result!=='object'||Array.isArray(result))throw new Error(`${label}应为 JSON 对象。`);
  return result;
}
