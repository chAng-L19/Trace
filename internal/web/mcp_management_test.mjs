import assert from "node:assert/strict";
import {settings,readConfigForm} from "./static/settings.js";
import {mcpForm,readMCP,mcpEditor,fillMCPEditor,parseMCPPaste} from "./static/workforms.js";
import {mcpTransport} from "./static/interactions.js";
const config={mcp:[{name:"existing",command:"node",env:{TOKEN:"[stored secret]"}}],local_tools:[],provider:{},context:{}};
const html=settings({settingTab:"tools",config,tools:[],skills:[],runs:[]});
assert.doesNotMatch(html,/id="mcp-editor"|id="mcp-form"|id="integration-form"/);
assert.equal((html.match(/data-action="mcp-new"/g)||[]).length,1);
const editor=mcpEditor();assert.equal((editor.match(/id="mcp-form"/g)||[]).length,1);
assert.equal((editor.match(/id="integration-form"/g)||[]).length,1);
assert.doesNotMatch(editor,/data-action="mcp-new"/);
assert.equal(html.includes("添加 / 编辑 MCP 服务"),false);
assert.doesNotMatch(html,/summary>连接表单|id="github-import"/);
assert.match(editor,/连接已有服务/);assert.match(editor,/从 GitHub 下载源码并接入/);
assert.match(mcpForm(config),/停用服务/);assert.match(mcpForm({mcp:[{name:"off",disabled:true}]}),/启用服务/);
const values={"mcp-name":"existing","mcp-original":"","mcp-transport":"stdio","mcp-command":"python","mcp-args":"","mcp-env":"TOKEN=[stored secret]","mcp-headers":"","mcp-dir":"","mcp-description":"","mcp-github_url":"","mcp-local_path":""};
const form={querySelector:selector=>({value:values[selector.slice(1)],checked:true})};
assert.throws(()=>readMCP(form,config),/同名/);
values["mcp-original"]=JSON.stringify(config.mcp[0]);
assert.equal(readMCP(form,config).mcp[0].env.TOKEN,"[stored secret]");
assert.throws(()=>readMCP(form,{...config,mcp:[{...config.mcp[0],disabled:true}]}),/配置已变化/);
values["mcp-original"]="";values["mcp-name"]="new";
assert.equal(readMCP(form,config).mcp.length,2);
const fields={"mcp-source":{value:"github"},"mcp-original":{value:""},"mcp-transport":{value:"stdio"},"mcp-command":{},"mcp-url":{},"mcp-json":{value:"[]",dataset:{configConflict:"true"}},"local-json":{value:"[]",dataset:{}}};
const panels=[{dataset:{mcpSource:"connect"}},{dataset:{mcpSource:"github"}}];
globalThis.document={getElementById:id=>fields[id],querySelectorAll:selector=>selector==="[data-mcp-source]"?panels:[]};
assert.throws(()=>readConfigForm(config,"tools"),/配置已更新/);
mcpTransport();assert.equal(panels[0].hidden,true);assert.equal(panels[1].hidden,false);
fields["mcp-original"].value=JSON.stringify(config.mcp[0]);
mcpTransport();assert.equal(fields["mcp-source"].disabled,true);assert.equal(fields["mcp-source"].value,"connect");assert.equal(panels[1].hidden,true);
delete globalThis.document;
console.log("MCP management: unified add modes, duplicate/stale edit guard, secret placeholders, toggle labels and JSON conflict guard passed.");

// Paste is a local preview; only readMCP constructs the subsequent save payload.
assert.match(editor,/value="json"/);assert.match(editor,/data-action="mcp-fill"/);
assert.match(html,/data-action="mcp-edit" data-index="0" data-service="existing"/);
const draft=Object.fromEntries([...editor.matchAll(/id="(mcp-[^"]+)"/g)].map(([,id])=>[id,{value:''}]));
const draftForm={querySelector:selector=>draft[selector.slice(1)]},get=id=>draft[id];
const http={url:'https://example.invalid/mcp',headers:{Token:'a=b'},disabled:true};
const preset=parseMCPPaste(JSON.stringify({mcpServers:{docs:http}}));
fillMCPEditor(preset,false,get);
assert.equal(get('mcp-source').value,'connect');assert.equal(get('mcp-transport').value,'http');
assert.equal(get('mcp-name').readOnly,false);assert.equal(get('mcp-enabled').checked,false);
assert.equal(get('mcp-headers').value,'Token=a=b');assert.equal(get('mcp-original').value,'');
assert.equal(config.mcp.length,1);
const added=readMCP(draftForm,config);
assert.equal(added.mcp[1].name,'docs');assert.equal(added.mcp[1].disabled,true);
assert.deepEqual(added.mcp[1].headers,http.headers);assert.equal('command' in added.mcp[1],false);
for(const enabled of [false,true]){
  for(const flags of [{enabled},{enabled,disabled:!enabled}]){
    const parsed=parseMCPPaste(JSON.stringify({mcpServers:{docs:{url:http.url,...flags}}}));
    assert.equal('enabled' in parsed,false);assert.equal(parsed.disabled,!enabled);
    fillMCPEditor(parsed,false,get);assert.equal(get('mcp-enabled').checked,enabled);
    const saved=readMCP(draftForm,config).mcp[1];assert.equal(saved.disabled,!enabled);assert.equal('enabled' in saved,false);
  }
  const before=structuredClone(draft);
  assert.throws(()=>fillMCPEditor(parseMCPPaste(JSON.stringify({...http,enabled,disabled:enabled})),false,get),/enabled 与 disabled 冲突/);
  assert.deepEqual(draft,before,'conflicting switches must not replace the existing draft');
}
for(const enabled of ['false',0,null])assert.throws(()=>parseMCPPaste(JSON.stringify({url:http.url,enabled})),/enabled.*布尔/);
const masked={...added.mcp[1],headers:{Token:'[stored secret]'}};
fillMCPEditor(masked,true,get);assert.equal(get('mcp-name').readOnly,true);
get('mcp-description').value='Only metadata';
const retained=readMCP(draftForm,{mcp:[masked]}).mcp[0];
assert.deepEqual(retained.headers,masked.headers);assert.equal(retained.disabled,true);
get('mcp-transport').value='stdio';get('mcp-command').value='fixture';
const converted=readMCP(draftForm,{mcp:[masked]}).mcp[0];
assert.ok(!('headers' in converted)&&!('url' in converted));assert.equal(converted.disabled,true);
const stdio={name:'docs',command:'fixture',args:['with space','--opt','','  ','line one\nline two'],env:{A:'a=b'}};
for(const input of [stdio,{mcp:[stdio]},[stdio]]){
  fillMCPEditor(parseMCPPaste(JSON.stringify(input)),false,get);
  assert.equal(get('mcp-headers').value,'');assert.equal(get('mcp-enabled').checked,true);
  assert.deepEqual(JSON.parse(get('mcp-args').value),stdio.args);
  const sent=readMCP(draftForm,config).mcp[1];assert.deepEqual(sent.args,stdio.args);assert.deepEqual(sent.env,stdio.env);
}
fillMCPEditor({...stdio,name:'existing'},false,get);
assert.throws(()=>readMCP(draftForm,config),/同名/);
for(const bad of [null,{},[stdio,stdio],{mcpServers:{a:http,b:http}},{...http,type:'sse'},{...stdio,args:'one two'},{...stdio,args:[null]},{...http,headers:{Token:'a\nB=c'}},{...http,command:'fixture'},{...http,disabled:'false'},{...http,description:{}}]){
  assert.throws(()=>parseMCPPaste(JSON.stringify(bad)),/MCP|HTTP|args|headers|disabled/);
}
assert.throws(()=>parseMCPPaste('{"token":"private-sample"'),error=>!error.message.includes('private-sample'));
assert.equal(config.mcp.length,1);

for(const raw of ['not JSON','{}','[1]']){
  fillMCPEditor(stdio,false,get);get('mcp-args').value=raw;
  assert.throws(()=>readMCP(draftForm,config),/启动参数.*字符串数组/);
}

// Common client aliases reach the actual structured save fields without loss.
for(const spec of [
  {name:'alias-http',url:http.url,http_headers:{Authorization:'Bearer fixture',X:'value'}},
  {name:'alias-stdio',command:'fixture',cwd:'/srv/fixture',args:['']},
  {name:'same-aliases',url:http.url,headers:{X:'value',Authorization:'Bearer fixture'},http_headers:{Authorization:'Bearer fixture',X:'value'}}
]){
  const parsed=parseMCPPaste(JSON.stringify(spec));
  assert.equal('cwd' in parsed,false);assert.equal('http_headers' in parsed,false);
  fillMCPEditor(parsed,false,get);
  const sent=readMCP(draftForm,config).mcp[1];
  if(spec.url)assert.deepEqual(sent.headers,spec.http_headers);else assert.equal(sent.dir,spec.cwd);
}
for(const spec of [
  {name:'conflict',command:'fixture',cwd:'/srv/one',dir:'/srv/two'},
  {name:'conflict',url:http.url,http_headers:{X:'one'},headers:{X:'two'}}
]){
  const before=structuredClone(draft),text=JSON.stringify(spec);
  assert.throws(()=>fillMCPEditor(parseMCPPaste(text),false,get),/冲突/);
  assert.deepEqual(draft,before,'conflicting aliases must leave the current form untouched');
}
