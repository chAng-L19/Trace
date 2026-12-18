import assert from 'node:assert/strict';
import fs from 'node:fs';
import vm from 'node:vm';

// Native dirty checked properties are independent of checked attributes. Exercise
// the real reconciler; this adapter deliberately does not couple the two.
const source=fs.readFileSync(new URL('./static/interactions.js',import.meta.url),'utf8');
const context=vm.createContext({});
vm.runInContext(source.slice(source.indexOf('const nodeKey='),source.indexOf('// Independently adapted')),context);
function checkbox(id,marker,checked=false){
 const attrs=new Map([['id',id],['type','checkbox'],...Object.entries(marker),...(checked?[['checked','']]:[])]);
 return {id,nodeType:1,nodeName:'INPUT',tagName:'INPUT',type:'checkbox',checked,value:'on',nextSibling:null,dataset:{},
  get attributes(){return [...attrs].map(([name,value])=>({name,value}))},
  hasAttribute:name=>attrs.has(name),getAttribute:name=>attrs.get(name)??null,
  setAttribute:(name,value)=>attrs.set(name,value),removeAttribute:name=>attrs.delete(name)};
}
function paint(old,fresh){context.parent={firstChild:old};context.next={childNodes:[fresh]};vm.runInContext('reconcile(parent,next)',context)}
const marker={'data-catalog-key':'run:evidence:one'},one=checkbox('evidence-one',marker),all=checkbox('catalog-all',{});
one.checked=true; // A real manual selection makes the native property dirty.
paint(one,checkbox(one.id,marker,true));paint(all,checkbox(all.id,{},true));
assert.equal(one.checked,true);assert.equal(all.checked,true);
paint(one,checkbox(one.id,marker,false));paint(all,checkbox(all.id,{},false));
assert.equal(one.checked,false,'cancel All clears the previously hand-selected dirty property');
assert.equal(all.checked,false);assert.equal(one.hasAttribute('checked'),false);assert.equal(all.hasAttribute('checked'),false);
paint(one,checkbox(one.id,marker,true));assert.equal(one.checked,true,'a later state selection can check it again');
const toggle=checkbox('mcp-toggle',{'data-switch':''},true);toggle.checked=false;
paint(toggle,checkbox(toggle.id,{'data-switch':''},true));assert.equal(toggle.checked,true,'persisted switches remain controlled');
const draft=checkbox('ordinary-form-field',{'data-config-checked':'false'});draft.checked=true;
paint(draft,checkbox(draft.id,{'data-config-checked':'false'}));assert.equal(draft.checked,true,'ordinary form drafts are not overwritten by state checkbox synchronization');
console.log('Checkbox reconciliation: dirty manual selection, select/cancel All, persisted switches and ordinary form drafts.');
