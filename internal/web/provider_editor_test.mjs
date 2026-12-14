import assert from 'node:assert/strict';
import {settings} from './static/settings.js';
import {addModelRow,readModelSettings,resetModelRows,providerKey} from './static/model-settings.js';
import {providerEditorSelection,providerEditorName,providerSaveFeedback} from './static/provider-profiles.js';
import {createProviderProbe} from './static/provider-probe.js';

const config={revision:'r1',active_provider:'fast',provider:{url:'https://default.invalid',model:'base',api_key:'[stored secret]'},providers:{fast:{url:'https://fast.invalid',model:'fast-model',api_key:'[stored secret]'},other:{url:'https://other.invalid',model:'other-model',api_key:'[stored secret]'}},context:{}};
const fastKey=providerKey('fast'),otherKey=providerKey('other');
const state={page:'settings',settingTab:'provider',config};
resetModelRows();
const html=settings(state);
assert.equal(providerEditorSelection(config),fastKey);
const modelArea=html.slice(0,html.indexOf('<details id="provider-additional-config"'));
const cards=[...modelArea.matchAll(/<article class="provider-profile-card"[^>]*>[\s\S]*?<\/article>/g)].map(m=>m[0]);
assert.equal(cards.length,3);
for(const [i,name] of ['default','fast','other'].entries()){
 const card=cards[i],active=name===config.active_provider;
 assert.doesNotMatch(card,/未启用|使用中|已连接|检测通过/);
 assert.ok(card.includes(`data-active="${active}"`));
 assert.equal(card.includes('<span class="provider-active-label">当前默认</span>'),active);
 assert.ok(card.includes(`data-provider="${name}" aria-pressed="${active}"`));
 assert.ok(card.includes(`id="profile-status-${providerKey(name)}">未检测</span>`));
}
assert.deepEqual([...modelArea.matchAll(/class="provider-editor-state">([^<]+)/g)].map(m=>m[1]),['已保存','当前默认','已保存']);
assert.match(modelArea,/id="provider-probe-panel"[^>]+data-status="unprobed"/);
assert.match(modelArea,/id="provider-probe-status"[^>]*>当前配置尚未检测</);
assert.match(html,/id="provider-save-apply"[^>]*hidden/);
assert.match(providerSaveFeedback({config},'',true).message,/fast.*继承默认的角色/);
assert.equal(providerSaveFeedback({config},'stale',true).error,true);
assert.match(providerSaveFeedback({config,cleanup_error:'cleanup-failed'},'',true).message,/cleanup-failed/);
const editingOther=settings({...state,providerEditor:otherKey});
assert.doesNotMatch(editingOther,/id="provider-save-apply"[^>]*hidden/);
assert.match(editingOther,/已有运行保留原模型绑定/);
assert.match(settings({...state,providerEditor:'77'}),new RegExp(`data-profile-panel="${fastKey}" >`));
assert.match(html,/data-profile-panel="default" hidden/);
assert.match(html,new RegExp(`data-profile-panel="${fastKey}" >`));
assert.match(html,new RegExp(`data-profile-panel="${otherKey}" hidden`));
assert.equal((html.match(/id="provider-probe-status"/g)||[]).length,1);
assert.match(html,/id="provider-save-apply"[^>]*data-config-activate="true"/);
assert.match(html,/class="provider-save-bar"><p data-form-feedback="true" role="status"/);
assert.doesNotMatch(html,/<details[^>]+(?:provider-additional-config|model-role-forms|model-price-forms)[^>]*\bopen\b/);
assert.equal((html.match(/data-model-provider=/g)||[]).length,2,'no empty provider form until Add');
const draftOne=addModelRow('providers'),draftTwo=addModelRow('providers');
assert.match(draftOne,/^draft-\d+$/);assert.notEqual(draftOne,draftTwo);
assert.equal((settings({...state,providerEditor:draftTwo}).match(/data-model-provider=/g)||[]).length,4);
resetModelRows();

const elements={};
const field=(id,value,base=value)=>elements[id]={value,dataset:{configBase:base}};
field('provider-editor-selection',fastKey);
for(const [index,name,p] of [['default','default',config.provider],...Object.entries(config.providers).map(([name,p])=>[providerKey(name),name,p])]){
 const prefix=index==='default'?'provider':'model-provider-'+index;
 if(index!=='default')field(prefix+'-name',name);
 for(const [id,key] of [['url','url'],['model','model'],['key','api_key']])field(prefix+'-'+id,p[key]);
}
for(const id of ['provider-probe-status','provider-probe-button','provider-probe-cancel','provider-probe-panel','provider-probe-time'])elements[id]={dataset:{}};
for(const key of ['default',fastKey,otherKey])elements['profile-status-'+key]={dataset:{}};
// Ordinary saves follow the renamed default without redirecting explicit bindings or transferring a stored key.
{
 const bound={...config,role_models:{worker:{provider:'fast',model:'fast-model'},stage_routes:[{provider:'fast',model:'fast-model'}]}};
 const draft=structuredClone(elements),read=c=>readModelSettings(c,id=>draft[id],selector=>selector==='[data-model-provider]'?[{dataset:{modelProvider:fastKey}}]:[]);
 draft[`model-provider-${fastKey}-name`].value='renamed';
 assert.throws(()=>read(bound),/更名后请重新填写 API Key/);
 draft[`model-provider-${fastKey}-key`].value='';
 const renamed=read(bound);
 assert.equal(renamed.active_provider,'renamed');assert.equal(renamed.providers.fast,undefined);
 assert.deepEqual(renamed.providers.renamed,{...config.providers.fast,api_key:''});
 assert.deepEqual(renamed.role_models,bound.role_models);assert.equal(bound.active_provider,'fast');
 assert.equal(read({...bound,active_provider:'other'}).active_provider,'other');
 draft[`model-provider-${fastKey}-name`].value='other';assert.throws(()=>read(bound),/唯一名称/);
 draft[`model-provider-${fastKey}-name`]={value:'new',dataset:{configBase:''}};
 for(const key of ['url','model'])draft[`model-provider-${fastKey}-`+key].dataset.configBase='';
 assert.equal(read({...bound,active_provider:''}).active_provider,'','adding a provider must not activate it');
}
const calls=[],events=[];
const probe=createProviderProbe({getState:()=>state,getElement:id=>elements[id],onChange:value=>events.push(value),api:(...args)=>new Promise(resolve=>calls.push({args,resolve}))});
const done=async(work,index,status='success')=>{calls[index].resolve({status,detail:'fixture response',elapsed_ms:7,checked_at:'2026-11-17T00:00:00Z'});await work};
probe.sync();
for(const key of ['default',fastKey,otherKey]){
 const badge=elements['profile-status-'+key];assert.equal(badge.dataset.status,'unprobed');assert.equal(badge.textContent,'未检测');
}
assert.equal(elements['provider-probe-panel'].dataset.status,'unprobed');
assert.doesNotMatch(elements['provider-probe-status'].textContent,/已连接|检测通过/);
let work=probe.start();
assert.equal(calls[0].args[2].provider,'fast');
assert.equal(calls[0].args[2].api_key,'[stored secret]');
await done(work,0);
assert.equal(elements['provider-probe-panel'].dataset.status,'success');
assert.match(elements['provider-probe-status'].textContent,/fast.*检测通过.*7 ms/);
assert.equal(events.at(-1).activeResult.status,'success');
assert.equal(elements[`profile-status-${fastKey}`].textContent,'检测通过');assert.equal(elements[`profile-status-${otherKey}`].textContent,'未检测');

// Editing a different profile keeps the active connection's result separate.
elements['provider-editor-selection'].value=otherKey;probe.sync();
assert.equal(events.at(-1).provider,'other');assert.equal(events.at(-1).status,'unprobed');assert.equal(events.at(-1).activeResult.status,'success');
work=probe.start();elements['provider-editor-selection'].value=fastKey;probe.sync();
assert.equal(calls[1].args[3].signal.aborted,true);await done(work,1);
assert.match(elements['provider-probe-status'].textContent,/fast.*检测通过/);
elements[`model-provider-${fastKey}-key`].value='';work=probe.start();
assert.equal(calls[2].args[2].api_key,'','cleared key does not become stored-secret sentinel');await done(work,2);
assert.equal(events.at(-1).matchesSavedConfig,false);
assert.notEqual(elements[`profile-status-${fastKey}`].textContent,'检测通过','unsaved key probe must not turn into a saved credential result');
const submitted=structuredClone(config);submitted.providers.fast.api_key='';
const stored={...submitted,revision:'r2'};probe.saved(submitted,stored);state.config=stored;probe.sync();
assert.equal(events.at(-1).status,'success');assert.equal(events.at(-1).matchesSavedConfig,true);
state.config={...stored,revision:'r3'};probe.sync();assert.equal(events.at(-1).status,'unprobed');
assert.equal(elements[`profile-status-${fastKey}`].textContent,'未检测');

// Rename never resolves a placeholder against default or another named secret.
elements[`model-provider-${fastKey}-name`].value='default';elements[`model-provider-${fastKey}-key`].value='[stored secret]';work=probe.start();
assert.equal(calls[3].args[2].provider,'fast');await done(work,3);
assert.equal(events.at(-1).matchesSavedConfig,false);
elements[`model-provider-${fastKey}-name`].dataset.configBase='';elements[`model-provider-${fastKey}-name`].value='new';
await probe.start();assert.equal(calls.length,4);assert.equal(events.at(-1).status,'failed');
assert.equal(providerEditorName(config,fastKey,id=>elements[id]),'new');
elements[`model-provider-${fastKey}-key`].value='new-key';work=probe.start();await done(work,4);
const newSubmitted=structuredClone(state.config);newSubmitted.providers.new={url:elements[`model-provider-${fastKey}-url`].value,model:elements[`model-provider-${fastKey}-model`].value,api_key:'new-key'};
const newStored=structuredClone(newSubmitted);newStored.revision='r4';newStored.providers.new.api_key='[stored secret]';
probe.saved(newSubmitted,newStored);state.config=newStored;elements[`model-provider-${fastKey}-name`].dataset.configBase='new';elements[`model-provider-${fastKey}-key`].value='[stored secret]';probe.sync();
assert.equal(events.at(-1).status,'success','new-profile result follows exact submitted credentials through redaction');
assert.equal(events.at(-1).matchesSavedConfig,true);
assert.doesNotMatch(JSON.stringify(events),/stored secret|api_key|https:/);
console.log('Provider editor: contextual layout, explicit additions, named/active separation, cancellation, empty key, save revision and rename credential ownership passed.');
