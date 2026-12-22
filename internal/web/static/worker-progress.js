import {btn,esc,label,short,when} from './ui.js';

const phases={model:'模型请求在途',tool:'工具执行',result_ready:'工具结果待提交',completed:'已结束',failed:'运行失败',unavailable:'状态来源不可用'};
const phaseName=phase=>phases[phase]||label(phase||'unknown');
const activeCall=call=>['started','running','waiting_tool'].includes(call.status);
const workerWait='等待子任务进展或新输入';

export function progressTime(value,missing='尚无记录'){
  return value&&!value.startsWith('0001-')&&Number.isFinite(Date.parse(value))?when(value):missing;
}

export function runPhase({run,actions,requests,responses}){
  if(run.status==='paused'&&run.pause_reason?.startsWith('waiting_input:'))return '已暂停 · 等待输入';
  if(!['running','waiting_tool'].includes(run.status))return label(run.status||'unknown');
  if(run.execution_active===false)return '当前未在工作台运行；点击“恢复运行”继续处理。';
  const active=(actions||[]).filter(activeCall);
  if(active.length){
    const wait=active.find(call=>call.name==='worker_wait');
    const tools=active.filter(call=>call.name!=='worker_wait').map(call=>call.local_name||call.name);
    const parts=[];
    if(wait)parts.push(`${workerWait} · worker_wait · 开始 ${progressTime(wait.started_at,'未知')}`);
    if(tools.length)parts.push('工具执行 · '+tools.join(' / '));
    return parts.join('；');
  }
  if(actions?.some(call=>call.status==='result_ready'))return '工具结果待提交';
  const latest=requests?.at(-1);
  if(latest?.id&&!responses?.some(response=>response.request_id===latest.id))return `模型请求在途 · 发出 ${progressTime(latest.created_at,'未知')}`;
  return label(run.status);
}

export function workerPhase(row){
  if(row.phase!=='tool')return phaseName(row.phase);
  const waiting=row.calls?.some(call=>call.name==='worker_wait'&&activeCall(call));
  const tools=row.tools?.join(' / ');
  return (waiting?workerWait:phases.tool)+(tools?' · '+tools:'');
}

function sourceDetails(row,key){
  const path=row.path.map(id=>esc(id||'未知')).join(' → ');
  const title=row.available?'来源':'登记引用';
  const parent=row.path.length>2?esc(short(row.parent_run_id))+' → ':'';
  const sequence=row.available?`<div>来源事件 #${esc(row.source_event_sequence)}</div>`:'';
  const settlement=row.available&&row.source_settlement_visit!==undefined?`<div>最近来源结算访次 ${esc(row.source_settlement_visit)}</div>`:'';
  const visitNote=row.available&&row.source_settlement_visit>row.parent_visit?'来源结算已超过父登记，访次关联未知。':'阶段和进展属于来源 Run，不表示已确认登记访次。';
  return `<details class="worker-origin" id="worker-origin-${key}"><summary>${title} · ${parent}${esc(short(row.source_run_id)||'未知')}</summary>
    <div>路径 <code>${path}</code></div><div>父运行 <code>${esc(row.parent_run_id)}</code></div>
    <div>${title} Run <code>${esc(row.source_run_id||'未知')}</code></div>
    <div>Worker <code>${esc(row.worker_id||'未知')}</code> · 父登记访次 ${esc(row.parent_visit)}</div><div>${visitNote}</div>${settlement}${sequence}<div>任务 ${esc(row.task_id||'未知')}</div></details>`;
}

function treeRow(row){
  const depth=row.path.length-1;
  const title=row.task_id||row.worker_id||'未知任务';
  const key=esc(JSON.stringify([row.parent_run_id,row.worker_id,row.source_run_id,row.parent_visit]));
  const head=`<li id="worker-node-${key}" style="--worker-indent:${(depth-1)*10}px">
    <div class="worker-node-title"><span>第 ${depth} 层</span><strong title="${esc(title)}">${esc(title)}</strong></div>`;
  if(!row.available)return `${head}<div class="worker-unavailable">状态来源不可用</div>${sourceDetails(row,key)}</li>`;
  const wait=row.waiting_for_input?'等待输入':row.waiting_for_workers?workerWait:'';
  const phase=wait||phaseName(row.phase);
  const status=!wait&&row.phase===row.run_status?'':' · '+label(row.run_status);
  const messages=row.pending_messages?` · 待投递 ${esc(row.pending_messages)}`:'';
  const help=row.open_help_total?` · 未解决求助 ${esc(row.open_help_total)}`:'';
  return `${head}<div>${esc(phase+status)}${messages}${help}</div>
    <dl><dt>最近活动</dt><dd>${progressTime(row.last_activity_at,'未知')}</dd>
      <dt>实质进展</dt><dd>${progressTime(row.last_progress_at,'未知')}</dd>
      <dt>来源更新</dt><dd>${progressTime(row.updated_at,'未知')}</dd></dl>
    ${sourceDetails(row,key)}
    ${btn('select','查看运行 ↗',`data-id="${esc(row.source_run_id)}" aria-label="查看运行 ${esc(row.source_run_id)}"`)}</li>`;
}

// Sapper v2 7b75e6f (MIT), _board_summary: one row per source. Activity
// and substantive progress stay distinct; neither is a liveness verdict.
export function workerTree(rows,readAt){
  if(!rows)return '<p class="note">整树进度尚未读取。</p>';
  const observed='页面观察时间 '+progressTime(readAt,'未知');
  if(!rows.length)return `<p class="note">本次观察没有后代记录。${observed}</p>`;
  const unavailable=rows.filter(row=>!row.available).length;
  return `<section class="worker-tree" aria-label="后代运行进度">
    <div class="section-label">整树进度 · 后代 ${rows.length}${unavailable?' · 来源不可用 '+unavailable:''}</div>
    <p class="note">${observed}<br>实质进展仅统计有时间记录的检查点、核验和发现。</p>
    <ol>${rows.map(treeRow).join('')}</ol></section>`;
}
