import {esc} from './ui.js';
import {providerKey,providerRows} from './model-settings.js';

export function activeProvider(config){
 const name=config?.active_provider||'default';
 return {name,provider:name==='default'?config?.provider:config?.providers?.[name]};
}

export function providerEditorSelection(config,selection){
 if(selection!==undefined&&selection!==null)return String(selection);
 const active=config?.active_provider||'default';
 return active==='default'||Object.hasOwn(config.providers||{},active)?providerKey(active):'default';
}

export function providerEditorName(config,selection,get=id=>document.getElementById(id)){
 const selected=providerEditorSelection(config,selection);
 return selected==='default'?'default':get('model-provider-'+selected+'-name')?.value.trim()||'';
}

// ARTEX dd57f6b system/llm: selecting an editor never activates the profile.
export function providerProfiles(config,selection){
 const {name:active}=activeProvider(config),selected=providerEditorSelection(config,selection);
 const saved=1+Object.keys(config.providers||{}).length;
 const profiles=[['default',config.provider||{},'default'],...providerRows(config)];
 return `<aside class="provider-profile-list" aria-label="模型配置">
   <div class="provider-list-heading"><h2>模型配置 · ${saved}</h2><button type="button" class="link-button" data-action="reload-settings">重新读取</button></div>
   <button type="button" class="provider-add" data-action="provider-profile-new">＋ 添加模型 API</button>
   <div class="provider-profile-items" data-scroll="provider-profiles">${profiles.map(([name,p,key],i)=>{
     const editing=selected===key,mock=name==='default'&&!p.url;
     return `<article class="provider-profile-card" data-editing="${editing}" data-active="${name===active}">
       <button type="button" class="provider-profile-select" data-action="provider-profile-edit" data-editor="${key}" aria-controls="provider-panel-${key}" aria-pressed="${editing}">
         <span class="provider-profile-name"><span id="profile-name-${key}" ${name?'':`data-placeholder="新连接 ${i-saved+1}"`}>${esc(name||`新连接 ${i-saved+1}`)}</span>${name===active?'<span class="provider-active-label">当前默认</span>':''}<span class="provider-draft-label" id="profile-draft-${key}" ${name?'hidden':''}>未保存</span></span>
         <span class="provider-profile-model" id="profile-model-${key}">${esc(mock?'Mock · 本地验证':p.model||'填写模型名称')}</span>
       </button>
       ${name?`<div class="provider-profile-actions"><span id="profile-status-${key}">${mock?'本地模拟':'未检测'}</span><button type="button" class="small" data-action="provider-profile-switch" data-provider="${esc(name)}" aria-pressed="${name===active}" ${name===active?'disabled':''}>${name===active?'默认配置':'设为默认'}</button></div>`:''}
     </article>`;
   }).join('')}</div>
   <p class="note">点击配置进行编辑。列表中的检测结果只对应已保存的连接。</p>
 </aside>`;
}

function hasEdits(root){
 return [...root.querySelectorAll('[data-config-base],[data-config-checked]')].some(el=>
   el.dataset.configChecked!==undefined?String(el.checked)!==el.dataset.configChecked:el.value!==el.dataset.configBase);
}

export function syncProviderCards(panels=document.querySelectorAll('[data-profile-panel]')){
 for(const panel of panels){
   const key=panel.dataset.profilePanel,name=document.getElementById(`model-provider-${key}-name`);
   const isNew=name?.dataset.configBase==='';
   document.getElementById('profile-draft-'+key).hidden=!isNew&&!hasEdits(panel);
   if(!isNew)continue;
   const title=document.getElementById('profile-name-'+key);
   title.textContent=name.value.trim()||title.dataset.placeholder;
   document.getElementById('profile-model-'+key).textContent=document.getElementById(`model-provider-${key}-model`).value.trim()||'填写模型名称';
 }
}

export function providerSaveFeedback(result,refreshError,activated){
 const name=result.config.active_provider||'default';
 if(result.cleanup_error)return {error:true,message:`配置已保存；旧连接清理异常：${result.cleanup_error}`};
 if(refreshError)return {error:true,message:'配置已保存；本页资源刷新失败，请重试'};
 return {error:false,message:activated?`已将「${name}」设为默认，仅影响新运行中继承默认的角色。`:`本页配置已保存；当前默认为「${name}」。`};
}

export function switchProviderProfile(config,name,form){
 if(name!=='default'&&!Object.hasOwn(config.providers||{},name))throw new Error('模型配置已变化，请重新读取后再选择。');
 if(!form)throw new Error('设置页面已变化，请重新打开模型配置。');
 if(hasEdits(form))throw new Error('请先保存或丢弃本页草稿，再切换默认模型配置。');
 return {...structuredClone(config),active_provider:name==='default'?'':name};
}
