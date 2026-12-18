import {esc,btn,empty,short,when} from './ui.js';
import {evidenceDetail} from './evidence.js';
import {runLink} from './run-management.js';
const sourceState=e=>({current:'当前版本',unverified:'版本固定 · 来源未验证',superseded:'历史版本',invalid:'来源失效',missing:'来源缺失',changed:'来源已变化',unknown:'来源未知',conflict:'来源冲突'}[e.source_status]||e.source_status||'版本状态未记录');

// The outer step is the disclosure; show its output when that step opens.
const operationDetail=(op)=>evidenceDetail({...op.evidence,verification:op.verification},{catalogRun:op.run_id,run:{id:op.run_id},actions:op.action?[op.action]:[],expandOutput:true});

const status=value=>esc(({verified:'来源完整',unverified:'含未验证操作',invalid:'来源失效',unknown:'来源未知',conflict:'来源冲突'})[value]||value||'待核对来源');
export const chainKey=entry=>entry.run_id+'/'+entry.chain.id+'/'+(entry.expected_hash||entry.chain.content_hash);
export function chainVisible(s,runID=''){
  const query=(s.chainQuery||'').trim().toLowerCase(),all=s.chainsScope!==undefined&&s.chainsScope!==runID?[]:s.chains||[];
  const entries=s.chainsPage?[...all]:runID?all.filter(e=>e.run_id===runID):[...all];
  if(runID&&!s.chainsPage)for(const ref of s.snap?.evidence_chain_refs||[]){
    if(entries.some(e=>e.run_id===ref.source_run_id&&e.chain.id===ref.chain_id&&(e.expected_hash||e.chain.content_hash)===ref.chain_hash))continue;
    const source=all.find(e=>e.run_id===ref.source_run_id&&e.chain.id===ref.chain_id);
    entries.push({...source,run_id:ref.source_run_id,run_goal:source?.run_goal||'来源会话缺失',chain:source?.chain||{id:ref.chain_id,name:'来源链路缺失',summary:'固定引用保留，来源记录当前不可读取。',steps:[]},verification:source?.chain.content_hash===ref.chain_hash?source.verification:'invalid',reference:true,purpose:ref.purpose,expected_hash:ref.chain_hash,reference_error:!source?'来源链路缺失':source.chain.content_hash!==ref.chain_hash?'链路与固定引用不一致':''});
  }
  return s.chainsPage?entries:entries.filter(e=>!query||JSON.stringify([e.chain,e.run_goal,e.purpose]).toLowerCase().includes(query));
}
function chainRow(entry,runID){
  const c=entry.chain,hash=entry.expected_hash||c.content_hash;
  const attrs=`data-run="${esc(entry.run_id)}" data-id="${esc(c.id)}" data-hash="${esc(hash)}"`;
  const differs=entry.expected_hash&&entry.expected_hash!==c.content_hash;
  const missing=entry.source_status==='missing'||!c.content_hash;
  const source=entry.run_deleted?'原会话已隐藏':missing?'来源链路缺失':entry.run_id===runID?'当前会话':`<a href="${esc(runLink(entry.run_id,{tab:'evidence'}))}">来源会话 ↗</a>`;
  const identity=encodeURIComponent(chainKey(entry));
  return `<article class="catalog-row" id="chain-${identity}">
    <div class="catalog-main">
      <button class="catalog-title" type="button" data-action="chain-detail" ${attrs}><strong>${esc(c.name)}</strong><span>${esc(c.summary)}</span></button>
      <div class="catalog-meta"><span>${c.steps.length} 个操作</span><span>${when(c.created_at)}</span></div>
      <span class="catalog-method">${esc(c.variant||'初始链路')} · 方法 ${esc(short(c.method_id)||'未记录')}${c.applicability?' · '+esc(c.applicability):''}</span>
    </div>
    <div class="catalog-origin"><strong>${entry.reference?'固定引用':'原始链路'}</strong>
      <span class="source-goal" title="${esc(entry.run_goal)}">${esc(entry.run_goal?.slice(0,100))}</span>
      <span>${source} · <code title="${esc(entry.run_id)}">${esc(short(entry.run_id))}</code></span>
      ${entry.purpose?`<span>引用用途：${esc(entry.purpose)}</span>`:''}
    </div>
    <div class="catalog-audit"><span class="status ${esc(entry.verification)}">${differs&&!missing?'当前内容 · ':''}${status(entry.verification)}</span>
      <span>${esc(sourceState(entry))}</span>${entry.history_readable===false?'<span>历史内容不可读取</span>':''}
      ${entry.source_reason?`<span>${esc(entry.source_reason)}</span>`:''}${entry.reference_error?`<span>${esc(entry.reference_error)}</span>`:''}
    </div>
    <div class="catalog-row-actions">
      ${entry.reference?btn('chain-unreference','取消引用',`${attrs} data-target="${esc(runID)}"`):btn('chain-detail','展开链路',attrs)}
      ${btn('chain-reference','引用到会话',attrs)}
    </div>
    ${differs?`<div class="chain-conflict"><strong>${missing?'固定来源缺失':'固定引用与当前版本不一致'}</strong>
      <span>固定 SHA256 <code>${esc(entry.expected_hash)}</code></span><span>当前 SHA256 <code>${esc(c.content_hash||'未记录')}</code></span></div>`:
      `<details class="catalog-version" id="version-${identity}"><summary>链路 ID 与校验值</summary><code>${esc(c.id)} · SHA256 ${esc(hash||'未记录')}</code></details>`}
  </article>`;
}
export function chainPanel(s,runID=''){
  const scoped=s.chainsScope===undefined||s.chainsScope===runID;
  const ready=scoped&&s.chains,entries=ready?chainVisible(s,runID):[];
  const page=ready&&s.chainsPage,error=scoped&&s.chainsError;
  const search=`<div class="catalog-filters chain-filters"><label>搜索证据链<input type="search" id="chain-query" data-ephemeral="true" value="${esc(s.chainQuery)}" placeholder="名称、会话目标、方法、经验或引用用途"></label>
    <p class="note">按操作顺序核对输入、输出和来源。引用不会重新执行，也不代表结论通过。</p></div>`;
  if(!ready)return search+(error?`<p role="alert" class="inline-error">${esc(error)}</p>`:'<p class="note" role="status">正在读取操作证据链…</p>');
  const pagination=page?`<div class="buttons">${btn('chain-page','最新一页')}${page.next_before?btn('chain-page','更早一页',`data-before="${esc(page.next_before)}"`):''}</div>`:'';
  const none=s.chainQuery?.trim()?empty('没有匹配的证据链','请调整搜索词，或切换到原始操作记录。'):empty('暂无操作证据链','原始操作单独保存。切换到「原始操作记录」即可查阅，不必先整理成链。');
  return `${search}${error?`<p role="alert" class="inline-error">${esc(error)} · 下方为上次读取的链路</p>`:''}
    <div class="catalog-actions"><span role="status">${page?`本页 ${entries.length} / ${page.total}`:entries.length} 条链路</span>${pagination}</div>
    <div class="catalog-list">${entries.length?`<div class="catalog-columns" aria-hidden="true"><span>证据链 / 操作</span><span>来源与用途</span><span>来源校验 / 版本</span><span>操作</span></div>${entries.map(entry=>chainRow(entry,runID)).join('')}`:none}</div>`;
}
export function chainDetail(entry){
  const c=entry.chain;
  const history=entry.history_readable===false?'不可读取':entry.history_readable===true?'可读取':'状态未记录';
  const usages=`<section><h4>方法与经验</h4><p>${esc(c.variant||'初始链路')} · ${esc(c.method_id||'独立方法')}</p>${c.applicability?`<p>适用条件：${esc(c.applicability)}</p>`:''}${c.lesson?`<p>经验：${esc(c.lesson)}</p>`:''}${c.derived_from?.length?`<p class="note">吸收 ${c.derived_from.length} 条来源链路的经验；保留各自固定版本。</p>`:''}${btn('chain-evolve','吸收新经验 / 新建方法变体',`data-run="${esc(entry.run_id)}" data-id="${esc(c.id)}" data-hash="${esc(c.content_hash)}"`)}</section>`+(entry.referenced_by||[]).map(r=>`<p>${esc(r.run_goal)}${r.purpose?' · 用途：'+esc(r.purpose):''}${r.run_deleted?' · 会话已隐藏':''} ${btn('chain-unreference','取消此引用',`data-run="${esc(entry.run_id)}" data-id="${esc(c.id)}" data-hash="${esc(r.chain_hash)}" data-target="${esc(r.run_id)}"`)}</p>`).join('');
  return `<div class="evidence-readable"><h3>${esc(c.name)}</h3><p>${esc(c.summary)}</p><div class="evidence-identity"><p>来源会话 · <code>${esc(entry.run_id)}</code>${entry.run_deleted?' · 已隐藏':''}</p><p>${esc(entry.run_goal)}</p><p class="note">${esc(sourceState(entry))} · ${esc(entry.source_reason||'来源与版本分别核对')} · 历史内容${history}</p><code>SHA256 ${esc(c.content_hash||'未记录')}</code></div><div class="toolbar">${btn('copy-link','复制固定版本链接',`data-href="${esc(runLink(entry.run_id,{tab:'evidence',chain:c.id,chain_run:entry.run_id,chain_hash:c.content_hash}))}"`)}<span class="status ${esc(entry.verification)}">${status(entry.verification)}</span><span>${c.steps.length} 个操作</span>${btn('chain-reference','引用到会话',`data-run="${esc(entry.run_id)}" data-id="${esc(c.id)}" data-hash="${esc(c.content_hash)}"`)}${btn('chain-export','导出整条链路',`data-run="${esc(entry.run_id)}" data-id="${esc(c.id)}" data-hash="${esc(c.content_hash)}"`)}${btn('chain-delete','移除链路组织记录',`data-run="${esc(entry.run_id)}" data-id="${esc(c.id)}" data-hash="${esc(c.content_hash)}"`)}</div>${usages?`<section><h4>整链引用</h4>${usages}</section>`:''}<ol class="evidence-chain-steps">${(entry.operations||[]).map((op,i)=>`<li><details id="chain-step-${i}" class="request-details"><summary>${i+1}. ${esc(op.label||op.action?.local_name||op.action?.remote_name||op.action?.name||'操作记录')} · ${status(op.verification)}</summary><p class="note">来源 ${esc(op.run_id)} / ${esc(op.evidence_id)}</p>${op.error?`<p class="inline-error">${esc(op.error)}</p>`:''}${op.action?`<h4>操作输入</h4><pre>${esc(op.action.arguments)}</pre>`:''}${op.evidence?operationDetail(op):'<p class="note">来源记录已缺失。</p>'}</details></li>`).join('')}</ol><details class="request-details"><summary>整链来源与校验值</summary><pre>${esc(JSON.stringify({source_run_id:entry.run_id,chain:c},null,2))}</pre></details></div>`;
}
export function chainComposeForm(entries,runs,selected=[],priorSteps=[]){
  const keys=new Set(selected);
  const prior=new Map(priorSteps.map((step,i)=>[step.run_id+'/'+step.evidence_id,{...step,order:i+1}]));
  const sorted=[...entries].sort((a,b)=>(prior.get(a.run_id+'/'+a.evidence.id)?.order||Infinity)-(prior.get(b.run_id+'/'+b.evidence.id)?.order||Infinity)||a.run_id.localeCompare(b.run_id)||(a.evidence.source_event_sequence||0)-(b.evidence.source_event_sequence||0));
  return `<form id="chain-compose-form" class="field-stack"><label>保存到会话<select id="chain-owner" required>${runs.map(r=>`<option value="${esc(r.id)}">${esc(r.goal)}</option>`).join('')}</select></label><label>链路名称<input id="chain-name" required placeholder="例如：入口定位 → 请求差异 → 结果核对"></label><label>用途与结果摘要<textarea id="chain-summary" required placeholder="说明这条链路解决什么问题、观察到了什么，以及复用条件"></textarea></label><p class="note">勾选相关操作，序号决定执行链路的展示顺序。保留失败和阴性操作的真实状态。保存只引用原记录。</p><ol class="evidence-chain-picker">${sorted.map((e,i)=>`<li><label class="checkbox-label"><input type="checkbox" name="chain-step" value="${esc(e.run_id+'/'+e.evidence.id)}" data-hash="${esc(e.evidence.content_hash)}" ${keys.has(e.run_id+'/'+e.evidence.id)?'checked':''}>${esc(e.action?.local_name||e.action?.remote_name||e.action?.name||e.evidence.type)} · ${esc(e.evidence.id)} · ${esc(e.run_goal)}</label><label>顺序<input type="number" name="chain-order" min="1" value="${prior.get(e.run_id+'/'+e.evidence.id)?.order||i+1}" aria-label="操作 ${esc(e.evidence.id)} 的顺序"></label><label>此步作用<input name="chain-label" value="${esc(prior.get(e.run_id+'/'+e.evidence.id)?.label||'')}" placeholder="简述该操作在链路中的作用"></label></li>`).join('')}</ol><div class="buttons">${btn('dialog-cancel','取消')}<button class="primary">保存整条证据链</button></div></form>`;
}
export function chainReferenceForm(entry,runs){
  return `<form id="chain-reference-form" class="field-stack" data-run="${esc(entry.run_id)}" data-chain="${esc(entry.chain.id)}" data-hash="${esc(entry.chain.content_hash)}"><h3>${esc(entry.chain.name)}</h3><p>${esc(entry.chain.summary)}</p><label>引用到会话<select id="chain-target" required>${runs.map(r=>`<option value="${esc(r.id)}">${esc(r.goal)}</option>`).join('')}</select></label><p class="note">整链保留原始来源和固定校验值，模型可读取每一步；不会自动重跑操作，也不计作目标会话的新执行。</p><div class="buttons">${btn('dialog-cancel','取消')}<button class="primary">引用整条链路</button></div></form>`;
}

export function chainMethodFields(entry,entries=[]){
  const c=entry?.chain;
  const parents=c?[{source_run_id:entry.run_id,chain_id:c.id,chain_hash:c.content_hash}]:[];
  const others=entries.filter(e=>e.verification!=='invalid'&&chainKey(e)!==(entry?chainKey(entry):''));
  const choices=others.map(e=>`<option value="${esc(JSON.stringify({source_run_id:e.run_id,chain_id:e.chain.id,chain_hash:e.chain.content_hash}))}">${esc(e.chain.name)} · ${esc(e.chain.variant||'初始链路')} · ${esc(e.run_goal)}</option>`).join('');
  return `<label>同时吸收其他链路经验<select id="chain-other-parents" multiple size="3">${choices}</select></label><input type="hidden" id="chain-method" value="${esc(c?.method_id||'')}"><input type="hidden" id="chain-parents" value="${esc(JSON.stringify(parents))}"><label>方法变体<input id="chain-variant" ${c?'required':''} placeholder="例如：命令行路径 / 浏览器路径 / 失败后的补充路径"></label><label>适用条件<textarea id="chain-applicability" ${c?'required':''} placeholder="什么前提下适用，哪些情况已失败"></textarea></label><label>本次吸收的经验<textarea id="chain-lesson" ${c?'required':''} placeholder="新观察、改进原因和仍待验证的部分"></textarea></label>${c?'<p class="note">将新操作与已有经验整理为新版本，旧链路和固定引用保留。跨运行组合不代表整链已重新执行。</p>':''}`;
}
