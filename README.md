# Trace

Trace 是一个支持 CLI 和 WebUI 的通用 AI Agent，用于研究分析、工具执行和多步骤任务处理。

- **任务管理**：保存运行记录，支持暂停、恢复和补充指令。
- **Worker 协作**：拆分任务并协调多个 Worker。
- **工具扩展**：接入模型服务、MCP、Skills 和浏览器工具。
- **过程追踪**：查看实时对话、探索链路、执行证据和报告。

## 启动

需要 Go 1.22+；模型—工具循环为内置 Go 实现。Node.js 22.19+ 仅供 web-analysis 静态分析工具使用。以下以 PowerShell 为例：

```powershell
go build -buildvcs=false -o trace.exe ./cmd/trace
.\trace.exe serve --addr 127.0.0.1:8765
```

浏览器访问 `http://127.0.0.1:8765`，在界面中配置模型服务并创建任务。

## 角色提示词

新 Run 按职责固定加载提示词：`prompts/agent.md` 保存共用规则，协调者追加 `coordinator.md`，执行 Worker 追加 `worker.md`，`execution_role="recon"` 的采集 Worker 仅追加独立的 `recon.md`，不继承 `worker.md`。Recon 的提示词选择独立于模型配置，未单独配置 Recon 模型时仍使用采集角色提示词。恢复及分支沿用已保存的提示词和哈希。精确识别的内置旧模板会在实际请求的 system 中追加当前运行政策说明，自定义提示词保持原文；保存的提示词与哈希不回写。

默认提示词随二进制嵌入；部署目录中的角色文件也应成套保留。`TRACE_PROMPT_FILE` 指向开头带 `<!-- trace:role-prompts:v2 -->` 标记的共用文件时，从同目录读取三份角色文件，缺失或空文件会报错。已有 v1 标记的自定义组合仍保留 Recon 继承 Worker 的旧行为。没有 v1/v2 标记的自定义单文件保持原行为，各角色使用该文件的完整原文。 CLI 恢复已有 Run 不依赖当前模板文件；后续派发新 Worker 时会读取配置路径，文件缺失会阻止新建，不会静默换成默认提示词。

## 协作与完成验收

协调者直接完成短的网络/VPN 健康检查，复杂独立研究再派 Worker。共享写资源使用稳定对象的 `resource_keys`；角色和工具选择都不替代运行时的所有权检查。只有需要独立认领、并行或交接时才拆任务，不要求每条命令建任务。

复杂子目标仍由普通 Worker 负责，可在现有共享容量内制定局部计划，必要时派发 Worker／Recon，并向父级交接关键发现和阻塞的原始来源。无需新增 `lead` 执行角色或固定三层流程；根协调者保留原始目标、跨任务优先级和总交付。

活动页展开“子 Worker · 整树进度”后，可查看合法登记的后代来源路径、阶段、求助及更新时间，并跳转原运行。最近活动、实质进展、来源更新时间和页面观察时间分别展示，静默不判失败。整树失效通知复用当前 Run 的一条 SSE，不修改该 Run 的事件游标，也不额外唤醒模型；断线或跨进程观察可能存在延迟，页面刷新失败会标记上次快照可能过期。

有限目标可以在计划任务的可选 `work_items` 声明对象身份与成功条件；覆盖判定要求它们匹配同一条原始观察。阶段完成后发现的剩余工作保存在 `trace_result.remaining`，后继任务通过 `continues` 关联，重启后继续保留。主控自己的剩余声明使用 `continues: [{"task_id":"$run","item_id":"声明ID"}]`，无需为保留来源标识 `$run` 创建任务或依赖。声明结构错误会阻止成功，已知 ID 可在后续声明补齐字段；无 ID 或数组结构错误会保留诊断，后续须显式完整重述剩余数组并覆盖全部已知义务才能解除。方法阻塞或放弃不表示必需目标已满足，未完成义务继续保留。探索图默认展示任务与结论，工作项、验收、回执和历史仍可展开、检索，原始 hint 保留。开放研究无需预先枚举全部目标。

创建 Run 的 API 可显式提供 `resource_limits.worker_ceiling`，字段为 `capacity`（1–32）、`source`（约束来源）和 `scope: "root-tree"`。该限制约束整棵任务树的 Worker 槽位；外部资源操作仍由任务的 `resource_keys` 协调。Worker 请求会分别显示耗时估算与真实预算，未配置预算时不会生成倒计时。

执行中若 Worker 访次或来源变化，原 Action 保持未知，先核对外部效果。现有工具核对 API 的 `content` 可显式提交 `{"executor_ownership_review":{"changed_event_sequence":123,"effects_reconciled":true,"observation":"实际核对经过与结论","evidence_ids":[]}}`，并在外层填写原 `request_id` / `call_id`；序号必须对应该 Action 的 `action_executor_changed`。这只解除经人工核对的归属占用，不把原始未知结果变成成功，也不替代真实进程清理或重放请求。


## 预算与工具上下文

Run 的 `budget` 和 `tree_budget` 各字段为 0 时不设置对应总额限制；显式正数仍会生效。任务的 `estimated_seconds` 只是耗时估计。单次工具、HTTP、模型请求的等待时限、Worker 等待、租约和退出清理有各自边界，不代表对象求解截止时间。`worker_wait` 省略秒数或传入非正数时默认等待 300 秒，正整数可覆盖本次等待。没有活动 Worker 时立即返回；状态变化、已保存的关键观察或可投递的新输入可提前唤醒。等待超时不取消 Worker，调用上下文取消则中断等待。派发前沿返回已启动 Worker、阻塞项和唤醒来源，零派发不等于完成。

模型首请求只加载角色/阶段核心工具及显式选择的 schema，其他内置与外部工具通过 `tool_search` / `tool_select` 按需加载。选择从下一次请求生效，不授予执行所有权。长工具回执仅在请求副本中缩短；原始 Action、参数和回执保留，可通过 `session_read` 按页读取。参数按 JSON Schema 严格校验，不做类型转换；副作用未知的动作保持 uncertain，恢复时先核对效果。

HTTP/API 优先使用 curl-cffi；原生 curl 可用于需要其参数或协议行为的场景。两者分别为 `curl-cffi` 与 `curl`，失败或 uncertain 后不会自动换客户端重放。TLS 默认验证，只能通过显式参数覆盖。

## 报告交付

新根 Run 默认 `report_policy: "final"`，内部 Worker 默认 `"on_request"`，先保存短结果、证据引用与剩余事项。API 创建 Run、计划任务的 `report_policy` 或 CLI 环境变量 `TRACE_REPORT_POLICY` 可显式选择 `final`、`on_request` 或 `all`；历史省略字段按原来的全部阶段报告合同处理，已有报告回执继续履行。

业务验收、资源清理与报告交付分别核对。补译每次处理一个文档的一种缺失语言，不执行目标工具。错误或缺项没有减少时暂停交付，保留已核实业务结果；显式补交复用原来源与 Worker visit。根 Run 显式补交结束后，排队业务输入留待独立操作。纯聊天没有研究交付义务时不生成缺译文回执。

报告正文与回执齐全但 CAS 文件缺失时，使用 `trace report-repair RUN_ID` 或 `POST /api/runs/{id}/reports/repair`（JSON `{}`）请求确定性修复。只有重新渲染的字节数和 SHA-256 与原回执完全相符才补文件；来源失效或文件损坏会保留未完成状态。读取接口不补造文件。

任务凭据通过已配置工具环境传给命令；工具环境中的 `TRACE_TASK_SECRET_*` 或凭据名称会作为脱敏来源。服务进程继承的任务变量须列入逗号分隔的 `TRACE_TASK_SECRET_ENVS`，这里列变量名。目标和交接使用环境变量引用，避免粘贴实际值；模型请求与新报告使用脱敏投影，原始证据与历史哈希保持原样。


## 配置读写

配置文件和更新 API 保留严格未知字段检查，拼写错误或未支持的扩展不会在下次保存时被静默丢弃。目前没有通用扩展字段命名空间；新增配置须定义实际消费方、类型校验、秘密值脱敏及导入导出语义。已有秘密值仍沿用配置中的保存／遮罩恢复机制。

## 任务文件与临时目录

`exec` 默认在 Store 的 `work-<RunID>` 中执行，本地工具未配置固定目录时也使用该目录。两者默认将 `TMPDIR`、`TMP`、`TEMP` 指向同一 Run 的 `.trace-tmp` 子目录；Worker 使用各自目录，重启后继续沿用。显式配置在本地工具 Manifest 中的环境变量仍优先，不改写原配置或模型命令。

永久删除时勾选“删除独占工作目录（含任务专用临时目录）”，会连同 Worker 的这些目录一起删除；不勾选则保留。已有工作目录的删除目前仅支持 Linux。返回的 `workdirs_deleted` 是实际清理成功的独占工作目录数；提交前失败会回滚并返回错误，记录删除提交后的清理未完成通过 `cleanup_warning` 返回。共享上传、原始输入、系统 `/tmp` 等目录外文件不在该选项的自动删除范围；硬编码 `/tmp/...` 或显式覆盖临时环境的工具仍可能把文件写到范围外，不能把 `TMPDIR` 当成文件系统隔离。

## 回归测试

维护变更通过 GitHub Pull Request 运行 `.github/workflows/pr-tests.yml`。PR 检查包含 Go 全包隔离回归、进程恢复专项、`go vet`、Node 页面回归、原生 Windows MCP／UTF-8 回归，以及所选 Web Analysis 的严格类型检查、构建、单元与 JSONL 集成测试；逐包日志与 `results.json` 作为 Actions 产物保留 30 天。发布使用同轮 CI 构建的 Linux 二进制。后续回归在 PR 中执行，以下命令说明 CI 复用的运行器及专项参数。

在已准备冻结工具运行时的 Linux/systemd 验收目录运行；输出目录放在源码之外：

```sh
env PATH="/path/to/go/bin:$PATH" python3 scripts/regression.py --output /path/to/results/full
```

```sh
env PATH="/path/to/go/bin:$PATH" python3 scripts/regression.py --output /path/to/results/race \
  --race --package ./internal/agent --run 'TestPiNatural|TestWorkerResume|TestWaitWorkers|TestFiveRealChildren'
```

大历史容量压力单独运行同一套真实五槽位/第六补位断言（原 2 万条 × 600 字符规模保留）：

```sh
env PATH="/path/to/go/bin:$PATH" TRACE_CAPACITY_MATRIX=1 \
  python3 scripts/regression.py --output /path/to/results/capacity \
  --package ./internal/agent --run '^TestCapacityMatrix/large_parent_slot_reuse$' --timeout 12m
```

默认正确性回归使用 256 条历史；它不替代上面的原规模容量压力。嵌套恢复夹具按本次 visit 的持久结算再模拟暂停，保留身份、下一任务解锁、动作不重放和清理断言。

每包分别编译一次、执行一次，测试组串行执行，默认执行所有 Go 测试包。专项用 `--package` 与 `--run` 选择；race 使用独立输出目录。编译和测试分别在 2 GiB systemd 单元内运行，测试保留 cgroup 执行隔离；默认控制器 1280 MiB、exec 聚合 512 MiB、Go GC 目标 1 GiB，可通过现有环境变量覆盖。沿用调用方的浏览器、HTTP 和其他冻结工具环境。

`results.json` 与逐包日志保留耗时、命令和真实退出码；任意编译或测试失败，脚本最终返回非零。全包已包含的普通测试无需另开多个重叠专项重复执行。Node、浏览器及 Docker 验收仍按对应交付范围单独执行。
