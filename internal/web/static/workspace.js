import {timelinePanel,eventActionButton} from './event-timeline.js';
import {directRunningWorkers,occupiedWorkerCount,canPauseRun,esc,btn,status,label,empty,json,when} from './ui.js';
import {workerSummary} from './workers.js';
import {conversation,conversationPagination} from './conversation.js';
import {eventLabel} from './event-labels.js';
import {attachmentPicker} from './attachments.js';
import {budgetPanel} from './workforms.js';
import {mailboxPanel,pendingMessages,runLink} from './run-management.js';
import {usagePanel,reportDeliveryStatus,reportDeliveryNotice,reportFilesMissing,reportRepairButton} from './delivery.js';
import {explorationPreview} from './graphs.js';
import {childReportGroups,childReportKey,childReportCounts} from './exploration.js';

export function childReportSummary(snap){
 const groups=childReportGroups(snap.child_reports).slice(-12),counts=childReportCounts(snap);
 if(!groups.length&&!(snap.totals?.child_reports>0))return '';
 return '<details id="workspace-child-reports" class="run-live-status"><summary>子报告 · '+esc(counts)+'</summary>'+groups.map(({report:r,versions})=>'<article class="subsection"><p>'+esc(r.task_id)+' · Run 状态 '+status(r.run_status)+' · 业务结果 '+status(r.result_status)+' · 登记答案 '+esc(r.answer_count??'未记录')+'</p><p>'+esc(r.summary)+'</p><p class="note">来源 '+esc(r.source_status||'待核对')+(r.current===true?' · 当前 visit':r.current===false?' · 历史 visit':' · visit 未核对')+' · 最近登记回执 · '+versions.length+' 个载入版本 · 清理 '+esc(label(r.cleanup_status))+' · 交付 '+(r.delivery_pending?'待完成':'未标记待完成')+' · 结算 '+(r.settlement_pending?'待完成':'未标记待完成')+'；不代表父任务成功。</p>'+btn('exploration-detail','回执详情 / 历史版本','data-current="true" data-id="'+esc('child-report:'+childReportKey(r,true))+'"')+btn('select','查看当前来源子运行 ↗','data-id="'+esc(r.source_run_id)+'"')+'</article>').join('')+btn('task-tab','探索图 / 固定报告版本','data-tab="assets" data-research-view="exploration"')+'</details>';
}


export function workspaceDialogueHead({run,messages_page}={},reader={}){
  const pause=run?btn('pause','暂停',`aria-label="暂停当前会话" ${canPauseRun(run)?'':'disabled'}`):'';
  return `<div class="workspace-dialogue-head"><div id="workspace-notice"></div><header class="workspace-heading"><span>运行对话</span><span class="workspace-resize-hint">拖动右下角调整高度</span>${pause}${btn('latest','最新 ↓','data-scroll-target="conversation" aria-label="回到对话最新内容"'+(run?'':' disabled'))}</header>${conversationPagination(messages_page,reader)}</div>`;
}

function instructionForm(s){
  const r=s.snap.run,disabled=r.status==='cancelled'?'disabled':'';
  const queued=['running','waiting_tool','paused'].includes(r.status);
  return `<form id="message-form" class="composer">
    <label for="message-content">补充指令<textarea id="message-content" required ${disabled} placeholder="${disabled?'此运行已取消，请先创建分支。':'输入后续要求或运行中的调整…'}"></textarea></label>
    ${r.status==='paused'?'<p class="note">已暂停：指令入队后，恢复运行时投递。</p>':''}
    ${attachmentPicker(!!disabled)}
    <label class="message-mode" for="message-kind">消息类型<select id="message-kind" aria-label="消息类型" ${disabled}>${queued?'<option value="steer">调整当前运行（入队）</option><option value="follow-up">当前回合后执行（入队）</option>':'<option value="message">发送并继续运行</option>'}</select></label>
    <div class="form-row"><button class="primary" ${disabled}>发送 →</button>${btn('operation-check','核对提交状态')}</div>
    ${s.messageAck?.run===r.id?`<p class="note" data-form-feedback="true" role="status">${esc(s.messageAck.text)}</p>`:''}
  </form>`;
}

function progressSummary(s){
  const snap=s.snap,r=snap.run,queue=pendingMessages(snap);
  const latest=(snap.requests||[]).at(-1),call=(snap.actions||[]).findLast(a=>['started','running','waiting_tool'].includes(a.status));
  const phase=!['running','waiting_tool'].includes(r.status)?label(r.status):r.execution_active===false?'当前未在工作台运行；点击“恢复运行”继续处理。':call?'工具执行 · '+(call.local_name||call.name):latest&&!(snap.responses||[]).some(response=>response.request_id===latest.id)?'模型正在生成':label(r.status);
  return `<section class="run-live-status">
    <div class="section-label">当前进度</div><p class="run-phase">${esc(phase)}</p>${reportDeliveryNotice(snap)}
    <dl class="key-values progress-metrics">
      <dt>整树有效占槽 / 上限</dt><dd data-worker-tree-capacity title="${esc(s.workerCapacity?.root_id||r.id)}">读取中</dd>
      <dt class="capacity-time">最近读取</dt><dd data-worker-tree-read-at>—</dd>
      <dt>直属运行中 Worker</dt><dd>${directRunningWorkers(snap)}</dd>
      <dt>本计划占槽 / 容量</dt><dd>${occupiedWorkerCount(snap)} / ${snap.plan?.capacity??'未记录'}</dd>
      <dt>计划任务</dt><dd>${snap.totals?.tasks??(snap.plan?.tasks||[]).length}</dd>
    </dl>
    <details id="workspace-run-metrics"><summary>更多运行数据</summary>
      <dl class="key-values progress-metrics">
        <dt>就绪工作项（非 Worker 数）</dt><dd>${snap.plan?.frontier?.length??'未记录'}</dd>
        <dt>等待投递</dt><dd>${queue.length}</dd>
        <dt>已知 token</dt><dd>${r.usage?.known_total_tokens??'未提供'}</dd>
        <dt>上下文窗口</dt><dd>${r.context?.window_tokens||'未记录'}</dd>
      </dl><p class="note">缺失 usage ${r.usage?.missing_usage_responses||0} 次；已知 token 非完整用量。</p>
    </details>
  </section>`;
}

export function runWorkspace(s){
  const snap=s.snap;
  const exploration=`<section class="task-exploration"><div class="panel-head">探索链路 ${btn('task-tab','完整探索图 ↗','data-tab="assets" data-research-view="exploration"')}</div>${explorationPreview(snap)}</section>`;
  return `<div class="run-grid task-workbench" role="region" aria-labelledby="task-tab-activity"><div class="workspace-column"><section class="panel workspace-panel">${workspaceDialogueHead(snap,s)}<div class="conversation" data-scroll="conversation" id="conversation-reader" role="region" tabindex="0" aria-label="运行对话；上滑加载更早消息，下滑加载更新消息">${conversation(snap,{lazy:true})}</div></section>${exploration}</div><aside class="task-inspector" aria-label="运行指令与状态"><section class="workspace-composer" aria-label="补充指令">${instructionForm(s)}${mailboxPanel(snap)}</section><div class="workspace-secondary" data-scroll="inspector">${progressSummary(s)}${workerSummary(snap)}${childReportSummary(snap)}${budgetPanel(snap.run)}${usagePanel(s)}</div></aside></div>`;
}

export function eventHistory(s){
  const all=[...(s.eventHistory?.events||s.snap.events||[])].sort((a,b)=>a.sequence-b.sequence),types=[...new Set([...(s.eventHistory?.types||[]),...(s.snap.events||[]).map(e=>e.type),s.eventFilter].filter(Boolean))];
  const visible=all.filter(e=>(s.eventsRaw||!['model_stream','tool_output','task_claimed'].includes(e.type))&&(!s.eventFilter||e.type===s.eventFilter)&&(!s.eventQuery||JSON.stringify(e).toLowerCase().includes(s.eventQuery.toLowerCase()))).slice(-100);
  return `${timelinePanel(s)}<div class="toolbar event-filters"><p class="note">当前 Run 持久序号 #${s.lastSeq||s.snap.run.event_seq||0} · 每页最多 100 条 · 原始记录完整保留</p>${btn('events-mode',s.eventsRaw?'查看摘要 / 错误':'查看全部原始帧',`aria-pressed="${!!s.eventsRaw}"`)}<label>检索事件文本<input id="event-query" data-ephemeral="true" type="search" value="${esc(s.eventQuery||'')}" placeholder="摘要、调用 ID、序号…"></label><label>事件类型<select id="event-filter" data-ephemeral="true"><option value="">全部类型</option>${types.map(type=>`<option value="${esc(type)}" ${type===s.eventFilter?'selected':''}>${esc(eventLabel(type))}</option>`).join('')}</select></label></div>${s.eventsError?`<p class="inline-error" role="alert">${esc(s.eventsError)}</p>`:''}<div class="buttons event-pages">${btn('events-page','最新一页',s.eventsLoading?'disabled':'')}${s.eventHistory?.has_more?btn('events-page','更早一页',`data-before="${esc(s.eventHistory.next_before)}" ${s.eventsLoading?'disabled':''}`):''}<span class="note" role="status">${s.eventsLoading?'正在读取事件…':`${visible.length} 条记录`}</span></div><div class="event-log" data-scroll="events">${visible.map(event=>`<article class="event-row"><span class="mono">${event.sequence}</span><span class="event-type">${esc(eventLabel(event.type))}</span><details id="event-${event.sequence}"><summary>${esc(event.summary||eventLabel(event.type))}</summary><pre>${json(event.data)}</pre>${eventActionButton(s.snap.run.id,event)}${btn('copy-link','事件定位链接',`data-href="${esc(runLink(s.snap.run.id,{tab:'events',event:event.sequence}))}"`)}</details><time>${when(event.created_at)}</time></article>`).join('')||empty(s.eventsLoading?'正在加载':'本页没有匹配事件','可切换原始帧、调整筛选或读取更早一页。')}</div>`;
}

export function artifactRows(snap){
  return (snap.actions||[]).flatMap(action=>(action.result?.artifacts||[]).map(ref=>({...ref,call_id:action.call_id,request_id:action.request_id,tool:action.local_name||action.name,arguments:action.arguments,archive:ref.kind!=='file'})));
}
export function finalReportStatus(snap){
  const archived=(snap.reports||[]).filter(r=>r.kind==='final'&&r.files?.length);
  const current=archived.findLast(r=>r.source_status==='current');
  const delivery=reportDeliveryStatus(snap),missing=(snap.reports||[]).some(r=>r.kind==='final'&&r.source_status==='current'&&reportFilesMissing(r).length);
  if(delivery)return delivery+(missing?' · 报告 CAS 文件缺失或不可读，需显式修复':'');
  if(missing)return '报告 CAS 文件缺失或不可读 · 需显式修复';
  if(snap.run.pause_reason==='child_report_delivery_pending')return '等待子报告';
  const optional=snap.run.report_policy==='on_request'&&!snap.report_delivery?.pending;
  if(current?.translation_status==='translation_missing')return optional?'当前版本有归档回执 · 其他语言按需生成':'当前版本有归档回执 · 待补译';
  if(current)return '当前版本有归档回执';
  if(optional)return '按需报告 · 未请求时无需双语归档';
  if(archived.length)return '仅有历史版本 · 未见当前最终归档';
  if(['running','waiting_tool'].includes(snap.run.status))return '运行尚未结束 · 未见最终归档';
  return '未见最终归档';
}
export function artifactsPanel(snap){
  const rows=artifactRows(snap),files=rows.filter(a=>!a.archive),archives=rows.filter(a=>a.archive);
  const cards=list=>list.map(a=>`<article class="evidence-card"><header><h3>${esc(a.name||a.filename||a.path?.split(/[\\/]/).at(-1)||(a.archive?`${a.tool||'工具'} · ${a.kind==='stderr'?'标准错误':a.kind==='mcp_result'?'MCP 返回':'标准输出'}归档`:label(a.kind)||'文件产物'))}</h3><div class="buttons">${btn('artifact','预览',`data-hash="${esc(a.hash)}"`)}<a href="/api/artifacts/${esc(a.hash)}/download" download="${esc(a.name||a.filename||'')}">下载原始字节 ↓</a></div></header><p class="note">${esc(a.purpose||a.description||(a.archive?'完整工具输出留档，用于复核执行结果。':'实际归档文件；用途以来源调用及文件内容为准。'))}</p><p class="note">${esc(a.mime_type||a.kind)} · ${Number(a.bytes).toLocaleString()} 字节 · 来源 ${esc(a.tool)} / ${esc(a.call_id)}</p><p class="hash">${esc(a.hash)}</p>${btn('action-detail','调用详情',`data-id="${esc(a.call_id)}" data-request="${esc(a.request_id||'')}"`)}</article>`).join('');
  const optional=snap.run.report_policy==='on_request'&&!snap.report_delivery?.pending;
  const reports=(snap.reports||[]).filter(r=>r.id),latest=new Map();for(const r of reports)latest.set(`${r.kind}/${r.subject_id}`,r.id);
  const languageFiles=r=>[['zh-CN','中文'],['en','English']].map(([language,label])=>{
    const f=r.files?.find(f=>f.name?.endsWith('.'+language+'.md'));
    return f&&r.id?`<a href="/api/runs/${encodeURIComponent(snap.run.id)}/export?format=report&amp;report_id=${encodeURIComponent(r.id)}&amp;language=${language}" download="${esc(f.name)}">${label} Markdown ↓</a>`:`<span class="note">${label}${optional&&!reportFilesMissing(r).includes(language)?' 按需生成':' 文件当前不可下载'}</span>`;
  }).join('');
  const reportCards=list=>list.map(r=>`<article class="evidence-card"><header><h3>${esc(({final:'最终总结',finding:'发现报告',stage:'阶段总结'})[r.kind]||'总结报告')} · ${esc(r.subject_id)} · v${r.version}</h3><span>${r.translation_status==='complete'?'生成时：中英文均已生成':'生成时：译文未齐'}</span></header><p class="note">来源版本 ${r.source_status==='changed'?'已变化；此文件保留历史内容':'已固定'}；报告归档不改变业务验收或清理状态。</p><p class="hash">${esc(r.source_digest)}</p><div class="buttons" aria-label="当前可下载文件">${languageFiles(r)}</div>${reportFilesMissing(r).length?'<p class="note" role="status">报告 CAS 文件缺失或不可读：'+esc(reportFilesMissing(r).join('、'))+'；需显式修复后重试，读取与下载不会自动修复。</p>':''}${r.missing_languages?.length?(optional?`<p class="note">未归档语言：${esc(r.missing_languages.join('、'))}；其他语言按需生成。</p>`:`<p class="inline-error">缺少实质译文：${esc(r.missing_languages.join('、'))}；双语报告交付尚未完成。</p>`):''}</article>`).join('');
  const current=reports.filter(r=>latest.get(`${r.kind}/${r.subject_id}`)===r.id),history=reports.filter(r=>latest.get(`${r.kind}/${r.subject_id}`)!==r.id);
  return `<section id="artifact-records" tabindex="-1">${reportDeliveryNotice(snap)}${reportRepairButton(snap)}<div class="section-label">总结报告 <span>${current.length} 项</span></div>${reportCards(current)||empty('暂无总结报告',optional?'内部交接按需生成报告，无默认双语交付要求。':'阶段、发现与最终总结会自动保存固定版本的中英文件。')}${history.length?`<details><summary>历史报告版本 · ${history.length}</summary>${reportCards(history)}</details>`:''}<div class="section-label section-gap">文件产物 <span>${files.length} 项</span></div>${cards(files)||empty('暂无文件产物','已登记的实际交付文件在此显示。')}</section><details class="section-gap"><summary>内部工具记录 · ${archives.length} 项</summary><p class="note">stdout、stderr、搜索与目录等原始输出保留在内部 CAS 和执行账本，不作为报告或交付文件。</p>${archives.map(a=>`<p class="note">${esc(a.tool)} / ${esc(a.kind)} · ${Number(a.bytes).toLocaleString()} 字节 ${btn('action-detail','核对调用',`data-id="${esc(a.call_id)}" data-request="${esc(a.request_id||'')}"`)}</p>`).join('')||'<p class="note">尚无内部输出归档。</p>'}</details>`;
}
