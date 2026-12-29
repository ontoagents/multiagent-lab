---
module: 智能体
topic: Harness 域事实源（总体实现方案·组件机制·演进跟踪）
desc: harness 技术沉淀单一事实点——总体实现方案（三支点/执行世界/运行与工具调用生命周期/配置面/安全模型/设计原则）、组件机制、已交付能力表（REQ/M 里程碑映射）、开放问题与诚实边界；域内文档导航
req: [REQ-14, REQ-190, REQ-191, REQ-201, REQ-202, REQ-203, REQ-204, REQ-206, REQ-214, REQ-219, REQ-224, REQ-231, REQ-232, REQ-225, REQ-317, REQ-322, REQ-323, REQ-330, REQ-354, REQ-355, REQ-356, REQ-360, REQ-362, REQ-561]
docs: ["02 §6 五层总纲", "38 号 B 阶段", "51 号体检", "17 §4.3"]
decisions: [D-O13]
synced: 2026-12-28
---

# Harness：设计、实现与演进（2026-10-01 沉淀，2026-12-28 总体方案补齐）

> **定位**：harness 域（工具装配/防护 hooks/审批 gating/验证背压/重试/沙箱运行后端/事件契约）的**单一沉淀与演进跟踪点**——读完 §一 即可掌握本产品智能体 harness 的整体实现方式，§二 为组件级细节。技术总纲历史形态见 `docs/02 §6 五层总纲`（2026-11-01 REQ-570 批次 1.5 起冻结：§1~§11 永不再编辑，现状叙述权威移交 handbook 00 导读＋53~56 五层域档——本档即 harness 现状单源，不复述冻结文本）；需求行以 `docs/01 §3.9` / `docs/18` 为准。
> **文档地图**（harness 相关内容分布在哪）：
> | 档 | harness 相关职责 |
> | --- | --- |
> | docs/02 §6 五层总纲 | 技术总纲**历史事实源**（层定义+代码承载对照；2026-11-01 冻结，现状只改本档） |
> | [38 号](docs/research/02_智能体/38_智能体演进路线建议_HarnessLoopGraph.md) | 分层理论与 B 阶段执行面补齐（**历史路线档**，B1~B5 已全部交付，不再更新） |
> | 51 号体检（2026-10-01，已清理） | harness 专项体检——结论归档于本档 §四，W 系列全部归并落地 |
> | docs/01 §3.9 + docs/18 | 需求行（§三表逐行映射） |
> | [17 号 §4.3](../01_整体设计/17_产品_信息架构与界面设计.md) | 侧板 Harness 页签 IA 定案（五层视角并列、审批开关迁侧板落点） |
> | [31 号](docs/research/02_智能体/31_智能体对接DeepSeek-Harness_可行性及方案分析.md) / [41 号](docs/research/02_智能体/08_调研预研/外部平台调研/41_DeepSeek-Harness_实现方案深度调研.md) | 外部 harness（dsh）对接方案与源码级参照 |
> | docs/20 | 冒烟检查行：S2.18（执行面）/2.24（分层侧板）/2.26（审批面） |
> | [54 号 Context](54_Context_设计实现与演进.md) / [55 号 Loop](55_Loop_设计实现与演进.md) / [56 号 Graph](56_Graph_设计实现与演进.md) | **姊妹域档**——五层各域事实源并列，五层总纲的域内展开 |

## 一、总体实现方案

### 1.1 定义与实现形态

harness = 模型之外「怎么把事做安全、做扎实」的一层。五层视角（Model/Context/Harness/Loop/Graph）中，**归 harness**：工具面（装配/来源/前缀）、防护（hooks/SSRF/安全根）、审批 gating、验证背压、重试、沙箱执行后端；**不归**：Context（预算/压缩/剪枝/召回）、Loop（迭代上限/轮间 checkpoint/续跑）、Model（连接/采样/推理后端选择）。侧板配置页签跨层聚合呈现，层职责以本口径为准。

**实现形态＝三个支点的组合**（services/backend/）：

1. **工具装饰链**——所有工具统一为 Eino `BaseTool`，装配期按固定次序逐层包装（封顶→容错→归一→审批→hooks）；harness 不改 Eino ADK 的图结构，只改挂进图的工具对象——模型调用任何工具都必须穿过整条链（§1.5）。
2. **ctx 事件汇**——运行开始时 `tool.WithEventSink` 把回调挂进 ctx（runner.go runOnce）；装配层与各包装层经 `tool.EmitEvent`（tool/sink.go）发结构化审计事件，与常规运行事件同走 `emitAndRecord`（SSE＋run_event 落库同源）；无汇（非运行期/单测）静默跳过。
3. **ADK checkpoint 中断恢复**——审批与 ask_human 共用同一机制：包装层返回 `compose.StatefulInterrupt`，ADK 存 checkpoint，runner 捕获后落 `conversation.interrupt_state` 并发 `run.interrupted`；用户决议经 `Resume` 携定向 `ResumeParams` 重入被中断的包装层消费（§2.3）。

两条基本性质：**每次运行全量重建**——`runOnce` 每次调用 `Assembler.Assemble`，不缓存装配产物（会话级覆盖/能力开关即时生效；唯一例外=MCP 工具清单 60s 进程内缓存〔REQ-356〕）；**每个模型节点各装配一次**——`assembleTools` 四个调用点：单 Agent 与各成员节点（buildOne）、协调者 agent-as-tool 模式、协调者 transfer 模式、plan_execute 执行器；成员以 ADK AgentTool 挂到协调者，不入审批包装（协作编排非外部副作用）。

### 1.2 总体结构

```
Agent 配置 ─┐
会话范围   ─┼─▶ Assembler.Assemble（每次运行重建）─▶ BuildResult ─▶ ADK ChatModelAgent ─▶ 模型循环
项目/任务态 ─┘

模型 tool_call ─▶ ToolsNode ─▶ 封顶 ─▶ 容错 ─▶ 归一 ─▶ 审批 ─▶ hooks ─▶ 工具本体（内部自防护）─▶ 结果回喂模型
```

`Assemble` 内部：由会话推导 `assembleScope`（本体挂载/项目归属/任务目录/会话级审批·技能覆盖）→ `resolveWorkRoot` 解析授权根 → `assembleTools` 11 步收集并包装工具（§2.1）→ `newChatModelAgent` 建图（Tools＋UnknownToolsHandler＋ModelRetry/Failover＋patchtoolcalls/summarization 中间件）。`BuildResult` 携带 Agent、Warnings（装配期降级，随 run.started 透出）、SourceOf（工具名→来源，tool.call 事件标注）、Snapshot（调试档装配快照）。

### 1.3 执行世界：harness 在哪儿生效

| 执行世界 | 进入条件 | 装配代码 | harness 生效 | 事件与落库 |
| --- | --- | --- | --- | --- |
| 进程内 | 默认 | 主平台进程 | **全量** | 直发 SSE＋run_event |
| 沙箱容器 | `runtime_backend`=docker/k8s/auto 且平台沙箱后端可用 | 容器内 `cmd/agentd`：凭 MANIFEST_TOKEN 拉取 Agent 配置→内存 SQLite→**同一份 Assembler/chat.Service** | 全量；`SANDBOX_EXEC_WORLD=1`（docker.go 注入）解锁 run_command 沙箱形态；work_dir 同路径 volume 绑定 | 容器 SSE→主平台透传＋落库，`backend` 标注实际形态；历史权威在主平台 |
| 外部 CLI | `inference_backend`=外部（dsh/Claude Code/OpenCode/Aider） | 不经装配链（`runExternal` 适配器） | **全部旁路**；技能/MCP 降为 instruction 注入（§2.7） | 适配器转译＋toolevents 单点归一（§2.6） |
| a2a 代理 | `runtime_backend`=a2a | 不经装配链（`runA2AProxy`） | 旁路（整次运行转发外部 Agent） | 转译 |

沙箱不可达：auto 分发前预检回退进程内＋run.warning；显式配置与平台实际形态不一致亦 run.warning（auto 免告警）。沙箱世界的会话范围见 §五.10。

### 1.4 一次运行的生命周期（harness 介入点）

```
Run(conv, agent, input)
├─ acquireRun 并发闸（同会话单运行）
├─ 分发序：a2a 代理 → 沙箱后端 → 外部 CLI → 进程内 runOnce（§1.3）
└─ runOnce
   ├─ ctx 注入：事件汇 / 调用者身份 WithCaller / 清单归属 WithTodoRun
   ├─ Assemble(agent, conv) → BuildResult（§1.2）
   ├─ 用户消息落库 → buildRunContext 历史·压缩·预算（Context 域）
   ├─ run.started：backend / 生效审批档 {mode,source} / 装配 warnings / 迭代上限生效值 / 调试档装配快照
   ├─ skill.loaded / ontology.unavailable / 召回链（Context 域）
   ├─ 执行：TurnLoop（默认，轮间 checkpoint＋steer 抢占）｜Runner.Run（工作流或 CHAT_TURNLOOP=0 回滚）
   │   每轮＝模型调用（Retry/Failover）→ tool_calls → ToolsNode → 包装链（§1.5）→ 回喂 → 终态判定
   │   中断＝StatefulInterrupt → handleInterrupted → interrupt_state 落库 → run.interrupted
   └─ runFinalize：助手消息落库 → verify_on_stop（§2.4）→ run.finished(completed|verify_failed) → 不变量检查

Resume(conv, answer)：定向 ResumeParams → 重入中断点 → 消费决议 → 续跑 → runFinalize（不跑 verify/不变量）
Stop(conv)：取消 runCtx → context.Canceled 经容错层原样上抛 → run.finished(stopped)
新消息遇旧挂起：abandonInterrupt（清 checkpoint 与 interrupt_state）
```

### 1.5 一次工具调用的生命周期（包装链，外→内）

| 层 | 代码 | 做什么 | 拦截/异常时 |
| --- | --- | --- | --- |
| ⓪ ToolsNode | model_assembly.go `newChatModelAgent`（REQ-676-ff89 分域归位） | Eino 按名分发；UnknownToolsHandler 接住幻觉工具名 | `{unknown_tool, available≤15, hint}` 回喂＋run.warning；不进包装链 |
| ① 封顶 | chat/toolcap.go | 结果 >12500 tokens→保首尾＋中省略标注，完整结果 spill 落授权根 `.ontoagents/caps/`；自封顶类（read_file/grep/glob/todo_write 等）跳过 | 改写结果，不报错 |
| ② 容错 | chat/toolerrors.go | 工具错误转结构化 JSON 回喂（含修正 hint）＋run.warning；流式中途错误保已收内容＋尾注 | **中断类与 context.Canceled 原样上抛**——挂起与停止语义依赖其穿透 |
| ③ 空参归一 | chat/toolargs.go | 空/纯空白参数→`"{}"`（GLM 等 Anthropic 兼容端点空 input_json_delta 致命解析） | — |
| ④ 审批 | tool/approval.go | danger/all 档挂起等人工决议（§2.3） | 首次＝StatefulInterrupt；deny＝拒答回喂；超时＝自动 deny |
| ⑤ hooks | tool/hooks.go | Pre 守卫 fetchGuard/cmdGuard/自定义 deny；Post 观测（§2.2） | Invokable 拒绝＝`{"denied"}` 回喂＋hook.denied；Streamable 拒绝＝返回错误（被②转回喂） |
| 本体 | tool/*.go | 工具自身校验：SafeJoin/SSRF 黑名单/CommandGuard/分页与体积上限 | 工具内错误→被②回喂 |

结果随后以 `tool.result` 事件落库（32KB 头尾截断）；写盘成功由 runner 发 `artifact.saved`。**整条链的失败语义统一为「结构化回喂代替报错终止」**——deny、守卫拒绝、工具失败、幻觉工具名、超限全部是 JSON 文本＋nil error 回喂模型，run 不中断；仅中断与用户取消两类错误穿透。

### 1.6 配置面与生效路径

| 配置（`store.Agent`，除注明外） | 作用 | 生效与优先级 |
| --- | --- | --- |
| tools | 内置注册表勾选 | 技能白名单/onchat 开关取并集补充；propose_assistant_config 仅内置助手保留 |
| connectors | 连接器白名单（最小权限第一层） | mcp 直通；k8s/ssh/devops 经平台托管插件服务；凭据服务端绑定不进工具参数 |
| runtime_backend | 执行世界 `""`/inprocess｜docker/k8s/auto｜a2a | 沙箱实际形态以平台运行环境（runtime_settings DB，REQ-191）为准 |
| inference_backend | 外部 CLI→harness 旁路 | 空＝eino-adk 自研 |
| tool_approval | off｜danger｜all | 会话级 conv.tool_approval：on＝保留档位、空档升 all；off＝关闭；来源随 run.started 透出 |
| approval_exempt / approval_timeout_hours | 豁免清单 / 挂起超时（小时，0=不限） | 仅作用于新挂起；超时在恢复重入时判定 |
| hooks | fetchGuard 启停＋自定义 deny 规则（迁移 046） | agent 级；cmdGuard 恒启用 |
| work_dir | 文件/执行原语授权根 | 任务目录 > 项目绑定目录 > work_dir > 默认 agent-files/{id}；无根即不装配文件工具 |
| host_exec | 主机形态 run_command＋job_* | 默认关；需绑定目录＋danger/all（§2.1 步骤 6） |
| verify_command | 收尾验证命令 | 空＝不验证 |
| sandbox_memory / sandbox_cpus | 容器资源 | docker 后端；默认 512m/1CPU |
| use_base_prompt | 基础提示词开关 | 默认开（三态指针）；AGENTS.md 链不依赖此开关 |
| onchat_mode / onto_ops | 能力开关→工具并入＋纪律段 | 默认关；未开不装配（不静默改配置） |
| 会话级（store.Conversation） | 本体挂载/项目归属/任务绑定/enable_skills/tool_approval | Assemble 时读入 assembleScope |
| 平台运行环境 | 沙箱后端实际形态 | DB 覆盖 env |

### 1.7 安全模型：纵深防御

| 风险 | 装配期 | 调用期确定性防线 | 环境/人工 |
| --- | --- | --- | --- |
| 未授权能力被使用 | 能力默认关不装配（host_exec/onto_ops/onchat_mode；delete_file、run_command 仅 danger/all 档装配） | 自定义 deny 规则 | 审批三档逐调用确认 |
| 路径逃逸 | 授权根解析；无根不装文件工具 | 工具内 SafeJoin（拒绝对路径/`..`＋符号链接实路径校验；delete 另加词法闸） | 沙箱 volume 边界（容器世界） |
| SSRF | — | fetchGuard pre-hook＋http_fetch 工具内黑名单（含重定向目标；仅 GET/10s/512KB） | http_fetch 属 danger 清单 |
| 危险命令 | run_command 三前置（执行世界/绑定目录/审批档） | cmdGuard pre-hook＋工具内 CommandGuard | 逐调用审批 |
| 输出洪泛 | — | 源头分页（read_file/grep/glob）→通用封顶 12500 tokens→事件 32KB 截断 | — |
| 绕过连接器授权 | 指向本平台 /mcp 或插件服务的 URL 拒绝装配 | — | 凭据服务端绑定 |
| 模型幻觉/失败炸 run | — | UnknownToolsHandler 回执；容错回喂 | — |
| 外部 harness 越权 | — | dsh 权限默认 deny | extApproval 人工决议 |

### 1.8 设计原则

1. **确定性优先、人工兜底**——可规则化的检查（hooks、工具内校验、装配门控）先做且零交互；只有不可静态判定的副作用才交人工审批。
2. **诚实降级，三处 fail-closed**——装配期失败一律告警继续（连接器/本体/技能/插件）；工具失败回喂模型；沙箱不可达回退进程内。fail-closed 仅：verify（超时/启动失败=验证失败）、审批包装失败（中止装配）、授权根缺失（不装文件工具）。
3. **结构化回喂代替报错终止**——见 §1.5；只有中断类与用户取消穿透。
4. **不静默改配置**——关闭的能力不装配（而非装配后被拒）；生效值随 run.started 透出（审批档/迭代上限/上下文档）。
5. **双保险**——每个高危能力都有 hook 层＋工具内自校验两道（§1.7），任一层失效另一层仍拦。
6. **单点**——事件汇 ctx 一处写入；外部事件归一 toolevents 一处；重试判定 `IsIdempotentRetryable` 一源；收尾 runFinalize 一处（runOnce/Resume 共用）。
7. **进程内 Go 注册表，不引外部脚本运行时**——hooks 是 Go 函数（守 D-O15）；工具经 `tool.Registry` 启动登记、按勾选实例化。
8. **受审批的调用必须可中断重入**——审批只走 Invokable 路径，纯流式工具在 danger/all 档装配即报错（§五.3）。

## 二、组件机制详解

### 2.1 装配链（assembleTools）

**步骤序**（通用纪律：先到先得＋重名告警；各步失败降级告警不阻断运行——审批包装的确定性失败除外）：

1. **内置勾选**——注册表 Compose 按 `agent.tools` 实例化；
2. **onchat 四工具**——OnchatMode 开启时自动并入（与手勾并集，来源标注 onchat）；
3. **技能白名单**——挂载且启用技能的工具并集（source=skill:{id}）；
4. **连接器/MCP**——mcp 直通（config.url）；k8s/ssh/devops 经平台托管插件服务（CONNECTOR_PLUGIN_ADDR）同一 MCP 管线；工具改名 `{连接器实例名}__{tool}`（mcp.go）；指向本平台 /mcp（自引用防循环）或插件服务（绕过授权）的 URL 拒绝装配；拉取失败幂等重试 N=2 后降级 connector.degraded（本次不加载）；清单缓存 TTL 60s〔REQ-356〕；
5. **本体 facade**——挂载运行方案时 onto_* 并入；OntoOps 开关门控 13 扩展件；失败 ontology.unavailable 降级（单次失败即降级不重试风暴）；
6. **文件/执行原语**——项目会话 save_file/list_files/read_file；常备 http_fetch、todo_write（仅会话内）、load_skill；授权根（§1.6 work_dir 行）内装 grep/glob/write_file/edit_file/read_file；**delete_file 与 run_command 另需审批档 danger/all 才装配**（默认档模型看不到＝显式授权能力）；run_command 双形态：沙箱世界（SANDBOX_EXEC_WORLD=1）或主机形态（host_exec，非沙箱诚实 warning），均需绑定目录＋审批档，主机形态附 job_output/job_status/job_kill；
7. **submit_review**——方案分歧结构化识别（REQ-553；仅模型显式 disagree 时挂起）；
8. **platform_cli**——二进制缺失诚实不装配；rw 命令内部自挂起（外层审批对其豁免）；
9. **hook 包装**（内层）；
10. **审批包装**（外层；danger 档只包危险清单成员；工具非 Invokable 或元信息不可读＝装配报错）；
11. **归一与 gating**——套上封顶/容错/归一三层（§1.5）＋propose_assistant_config 内置助手专属剔除并告警。

步骤 9~11 共同决定 §1.5 的包装次序：hooks 紧贴本体，审批居中，归一/容错/封顶在最外。纯流式工具（off 档）不经 Invokable 断言，封顶层对其不生效。

### 2.2 HookChain

- **链构成**（BuildHookChain，agent 级）：fetchGuard（http_fetch 内网/环回地址预检；agent 级开关可停）＋cmdGuard（run_command 危险命令模式表，恒启用）＋自定义 deny 规则（工具名 glob＋参数子串大小写不敏感；guard=custom:<规则名> 可归因）。ag 为 nil 返回默认链。
- **执行语义**：PreHook 拒绝→调用不执行，Invokable 路径返回 `{"denied": <原因>}` 回喂（不结束轮次），Streamable 路径返回错误；同时发 hook.denied（guard/tool_name/args_digest ≤200 字节/reason）。PostHook 仅在 Invokable 成功后观测（只读）。
- **纪律**：hook 不改写参数与结果（日志/UI/执行一致性）；空链不包装零开销；双接口工具保留 Invokable/Streamable 两路径。

### 2.3 审批 gating（挂起-恢复状态机）

- **档位**：off/danger/all；会话级覆盖＞agent 级（§1.6）。danger＝危险清单：内置写类（write_file/edit_file/delete_file/save_file/todo_write/ontochat_save）＋http_fetch/run_command＋连接器/MCP 前缀工具——ontology/oo 前缀免审（ontology spec 写类 upsert/delete 例外入审）；MCP 官方 annotations readOnlyHint=true 免审/false 全审/**无标注保守全审**（REQ-392/M188）。
- **状态机**（approval.go）：
  1. 首次调用（非豁免）→ `compose.StatefulInterrupt`（ApprovalInfo 外显＋ApprovalState 含 SuspendedAt UTC）随 checkpoint 持久化→run.interrupted→前端审批卡；
  2. 恢复重入**先过超时门**（ApprovalTimeoutHours>0 且超时→自动 deny，decision_source=timeout；过期批准与新增豁免均不能覆盖；零值/旧挂起无时间戳=不限、不回溯）；
  3. 定向决议 approve→执行内层（approval.granted）；deny→结构化拒答回喂（approval.denied decision_source=manual）；
  4. 恢复的是别的中断点→原样再中断，保状态等待；
  5. 豁免清单只作用于新挂起，不影响已挂起决议。
- **外部通道差异**：dsh 权限挂起活在当前 run 内（非 checkpoint），POST ext-approval 决议即时生效（approve 映射首个 allow 选项，SSE 保持打开 turn 继续）。

### 2.4 verify 背压与重试

- **verify_on_stop**：agent.verify_command 非空时，收尾 completed 前在授权根执行 sh -c，**10s 超时 fail-closed**；失败→verify.failed＋run.warning（输出截断 1500）＋run.finished reason=verify_failed；通过→verify.completed；REQ-553 规则档可转人工裁决 pending。「失败自动回传模型迭代修复」循环不做。
- **重试**：幂等白名单（context deadline/connection reset/5xx/429·rate limit）N=2 指数退避 200ms 起；消费点＝装配期 MCP 拉取＋模型调用（REQ-452 ModelRetryConfig.ShouldRetry，`MODEL_RETRY_MAX` 可调）；主动取消不重试；主连接持续失败另有 ModelFailover 按序切换（切换即 run.warning）。

### 2.5 沙箱执行后端

- 形态：inprocess/docker/k8s/auto（REQ-190）＋agent/run 两作用域（agent 域复用常驻实例；run 域每次新实例用后即清）；runtime_settings DB 覆盖 env（REQ-191）；启动对账/确定性路由/端口探测/回环绑定（REQ-236）。
- auto 路由：候选序 k8s→docker 逐个探测（单候选 3s），**lastGood 粘滞**（稳态先探上次成功档，环境变化自动换档）；全部不可用→ErrNoSandbox；Start 级失败诚实报错不静默换档（避免半创建实例）；Stop 全候选幂等双删。
- 容器规格（docker.go）：--memory/--cpus（默认 512m/1CPU）、host-gateway 别名回访主平台、work_dir 绝对路径同路径 volume、本体平面地址透传、healthz 就绪等待（默认 60s）。

### 2.6 事件契约

- run_event 全集：run.started（生效审批档/迭代上限/装配 warnings）/run.warning/run.finished（completed/stopped/interrupted/paused/verify_failed）/run.error/run.interrupted/state.changed/tool.call·tool.result（32KB 截断）/artifact.saved/verify.completed·verify.failed/approval.granted·denied（decision_source）/hook.denied/connector.degraded/skill.loaded/ontology.unavailable/companion.hit。
- **外部适配器单点归一**（toolevents.go，进 SSE＋落库前唯一规范化点）：name→tool_name、args/args_raw→arguments、tool_call_id 透传；不留旧键别名——外部后端工具调用自此计入轨迹面板配对与 agenteval 轨迹断言。
- 渲染消费（归 web 呈现域）：TraceDrawer 连续 delta 归并＋四泳道时序条（REQ-284）、过程调用树（REQ-317/323）。

### 2.7 外部推理后端旁路

- 外部 CLI 后端时平台装配链全部不生效——工具/审批/hooks/verify/沙箱配置均不作用于它；技能/MCP 降为 instruction 注入；侧板治理面诚实降维＋保存校验双防线（51 号 W5 定案④）。
- dsh 双通道：acp.go **ACP 主通道**（长驻 stdio/session 语义转译；权限默认 deny，权限请求转审批 extApproval）；sdk.go **SDK 审计通道**（`--profile sdk`：session.event 全量转译 external.audit 落 run_event——治理面 sandbox/approval＋请求面 request/header/context 仅此通道可见）；生命周期面（resume/取消/MCP）归 ACP 主通道。一次 Run＝一进程一会话一轮。

### 2.8 提示词侧随装配注入

- **基础提示词**（harness_prompt_version=v3，baseprompt.go）：环境/工具纪律（含文件工具路由行）/输出纪律/执行纪律（计划先行·查证不反问·持续推进·完成自验·清单收尾）＋后台任务段（job_output 挂载时）；agent.use_base_prompt 默认开。
- **AGENTS.md 链**：绑定目录内 AGENTS.md 注入（SafeJoin 65536 预算截断标注；不依赖开关）。
- **条件段**按装配面 sc.ToolNames 注入（无工具 agent 只得无条件句）；能力纪律段（onchat/onto_ops）与任务简报段（task_brief/task_workdir）随开关/会话形态注入；全部经 instructionSegments 透镜可辨 source（REQ-311 审计透镜）。

## 三、实现现状（已交付能力表）

| 能力 | REQ | 里程碑 | 状态 | 验证 |
| --- | --- | --- | --- | --- |
| 上下文工程（相邻层前置） | REQ-201 | M37 | ✅ | 真机 11/11 |
| 执行面原语+hooks 骨架+verify 背压+重试 | REQ-202/203 | M38 | ✅ | 真机 12 断言 |
| Loop 持久化 checkpoint/续跑/usage | REQ-204 | M39 | ✅（核心） | 真机 9/9 |
| 连接器统一抽象+插件服务+凭据加密 | REQ-214 | M46 | ✅ | 真机 GLM run |
| 分层侧板 Harness/Context/Loop/Graph 页签 | REQ-219 | M50 | ✅ | headless 16/16 |
| dsh 通道面 S1+S2（外部 harness：ACP session 转译/权限默认 deny→权限请求转审批 extApproval〔决议活在 run 内〕+SDK 审计通道；侧板诚实降维+保存校验双防线随 W5 定案④ 兑现） | REQ-206 | M41 | ✅（S3 可选待领取） | stub ACP 单测 |
| 事件契约（审计事件/32KB 截断/独立 verify 事件/connector.degraded/hook.denied/approval.granted·denied 带 decision_source/run.started 审批档透出） | REQ-224 | M52 | ✅ | 单测+真机 |
| 审批三档+豁免+挂起超时+生效透出+装配预览 | REQ-231 | M58 | ✅ | danger 命令无审批前副作用；过期批准自动拒绝；新增豁免不影响旧挂起决议 |
| 沙箱纵深（work_dir volume/run_command 三前置；出网策略评估不做） | REQ-225 | M53 | ✅ | 执行世界/目录/审批三前置；danger 与 all 档逐调用审批 |
| hooks 可配置化（agent 级 fetchGuard 启停/自定义 deny 规则；迁移 046 hooks_json+BuildHookChain agent 级装配+GET /api/hooks 生效链+hooks 卡后端读取） | REQ-232 | M59 | ✅ | 单测+headless 7/7 smoke/req225/ |
| 审计族 live 透出（审批决议/守卫拦截/验证背压/连接器降级/产物/CLI 运行中进聊天流） | REQ-311 A1 | M115 | ✅ | 真机 connector.degraded live 卡+UI 16/16 |
| 对话执行过程树形化（tool_call_id 栈式调用树，委派嵌套为子节点；live 展开/完成收起摘要行） | REQ-317 | M119 | ✅ | 真机 GLM 三调用链+UI 14/14 smoke/req317/ |
| 对话窗口交互重排（过程显示三档迁头部 ops 行/伴生选择器迁输入区 chips 行/移除迭代静态标签；顺修伴生切换盲清 title→patchConv 合并式） | REQ-322 | M124 | ✅ | UI 22/22 smoke/req322/ |
| 对话过程可观测三整理（过程面板=显示档+采集档+关系说明/伴生沉淀卡归组/执行树叶级收放；顺修委派归组劈组→整轮一棵树） | REQ-323 | M125 | ✅ | 真机 GLM 项目委派链+UI 21/21 smoke/req323/ |
| 伴生沉淀过程呈现解耦（过程事件出聊天流进悬浮胶囊 CompanionCapsule/companion.hit 保留流内/live 完成卡改插助手消息之后；前置件=收尾轮询游标修复 order=desc+sawDone 基线闸） | REQ-330 | M129 | ✅ | 真机 GLM 伴生链+UI 17/17 smoke/req330/ |
| 对话界面配置归位与会话文件附加（TraceDrawer 去设置化/头部 ⋮ 会话设置=会话级配置单一入口/发送框收敛/附件上传入工作目录/智能体默认工作目录 agent-files/{id}） | REQ-336 | M136 | ✅ | UI 20/20 smoke/req336/ |
| 对话式本体构建工具组（ontochat_start/turn/save/export_ttl 四件包装构建平面 REST；Registry 注册不进默认 agent 工具集、显式勾选或能力开关生效；save 入 danger 档=审批双保险；导出≠入库） | REQ-354 | M154/M160 | ✅ | 单测+真机全链+审批链真机+headless 8/8·15/15 smoke/req354/ |
| MCP 工具清单装配缓存（serverName+URL+认证头指纹 key〔凭据变更即失效〕/TTL 60s 可调/失败不缓存降级沿旧/上限 64；边界=listChanged 长连接订阅不做） | REQ-356 | M156 | ✅ | stub MCP server 单测 3 组 |
| 伴生图语义检索工具+自动入图基准门控（companion_search 内置工具〔tool→companion 环经装配闭包破 REQ-355 R2〕+AutoIngestGate 钩子+RecallFloorGate 冻结验证集门控 τ 默认 0.60+迁移 051 reject_reason 归因） | REQ-358 | M158 | ✅ | 门控 stub 单测+真机 eval（词法 0.033/向量+2跳 1.000） |
| 对话建本体能力产品化（Agent.OnchatMode 开关+侧板分区+装配自动并入四工具+内置纪律段注入〔引导段手工粘贴退役〕+OntoChat 页面渠道 build/handoff 双模式+平台助手默认挂载+本体工程师预设） | REQ-360 | M161 | ✅ | 单测+headless 29/29 smoke/req360/+真机 5/5 |
| 平台助手管理面 CLI 化（ontoapi 单二进制 manifest 26 端点三档分级〔ro 直行/rw danger 审批/deny 拒绝〕+platform_cli 免沙箱直 exec 可信二进制+EnsureAssistantTools 基座 11 工具） | REQ-561 | M368 | ✅ | chat/api 单测+真机 |
| 工具失败容错回喂（错误转结构化 JSON tool result 回喂〔hint 含截断调参指引〕+run.warning 留痕；中断类与 context.Canceled 原样透传保挂起/停止语义；流式工具保 StreamableTool 断言） | 报障迭代 2026-10-20 | — | ✅ | chat 单测 6 组+UI headless 10/10 smoke/toolerr-iter/ |
| 工具事件契约规范单点（NormalizeExternalToolEvent：外部三适配器 name/args 历史键归一 tool_name/arguments+tool_call_id 透传，不留旧键；外部工具调用自此计入轨迹配对与评测断言） | REQ-627-2881① | M435-2881 | ✅ | 规范化 8 例单测+chat/inference/agenteval 三包绿 |
| agenteval 多步任务集+度量护栏（7 题夹具集〔testdata/multistep/〕+MinToolCalls≥3 硬断言+FileCheck 一票否决+Judge 超时 120s 默认+AGENTEVAL_SET=seed\|multistep\|all） | REQ-627-2881②③ | M435-2881 | ✅ | agenteval 单测 5 组+三包绿 |
| 未知工具名回执回喂（两处 ToolsNodeConfig 设 UnknownToolsHandler：幻觉工具名返回 {unknown_tool+available+hint} 结构化回执+run.warning，不再 NodeRunError 炸 run） | REQ-628-3f9a① | M436-3f9a | ✅ | chat 单测 TestUnknownToolReceipt |
| 文件编辑与读取基础件（edit_file 字面精确编辑〔唯一匹配/多命中 line_hint 回执零写入/replace_all〕+read_file 行分页 ≤2000 行且 ≤50KB+grep 250 命中跳 dist+glob 1000；自研薄原语非 Eino filesystem——审批/hooks 管线同构优先） | REQ-629-178f | M437-178f | ✅ | tool 包单测 6 组 |
| 主机命令执行（agent.host_exec 显式开关默认关+绑定目录+审批 danger/all 三前置；120s/600s；退出码数据化；后台 job_output/job_status/job_kill〔进程内存态 lost 如实〕；装配双形态 switch 沙箱世界零变化；**不是沙箱不宣称隔离**） | REQ-630-041f | M438-041f | ✅ | 迁移 091+tool 单测 5 组+chat 装配闸 |
| 平台基础提示词+AGENTS.md 链（基础提示词四段 use_base_prompt 默认开〔迁移 093 三态〕+AGENTS.md 根文件 SafeJoin 65536 预算截断标注+透镜 base_prompt/agentsmd 两段；关闭=用户指令逐字回归） | REQ-632-98e1 | M440-98e1 | ✅ | 迁移 093+chat 单测 4 组 |
| 基础提示词 v2·执行纪律层（工具纪律增文件工具路由行+执行纪律段恒注入〔计划先行/查证不反问/持续推进/完成自验〕+后台任务段；条件段按装配面 ToolNames 注入；harness_prompt_version=v2） | REQ-665-47f0 | M475-47f0 | ✅ | chat 单测 6 组 |
| 文件删除原语 delete_file（授权根内 SafeJoin+符号链接双闸；**装配闸=审批档 danger/all** 默认档不装配；危险清单逐调用审批、豁免清单可免审） | REQ-666 | M476-9ef5 | ✅ | tool 双闸用例+chat 装配闸三态+端到端审批真删（20 号 4.337） |
| 智能体侧板「执行·Harness」分区重排（运行/文件安全根/执行开关/工具审批/防护与审计五卡＋开关行）＋执行面原语装配预览（按表单值推导装配状态）＋工具预览按来源分组＋危险计数 | REQ-666 | M476-9ef5 | ✅ | web build+实例走查截图（20 号 4.337） |
| 任务清单生命周期+按轮封存（todo_write cancelled 终态+清空+patch 保序；迁移 099 conversation.todo_run_id+ctx 运行归属；新用户轮不继承非本次运行写的清单；交付卡兜底只读本轮清单） | REQ-668 | M478-79d0 | ✅ | tool 生命周期三组用例+chat 端到端（20 号 4.338） |
| 任务清单回注+收尾纪律（buildRunContext 尾部 System 快照〔续跑=当前清单全文/新轮=上轮未收尾 ≤10 项〕+基础提示词 v3 收尾子句） | REQ-668 | M478-79d0 | ✅ | chat 回注用例+v3 文案断言（20 号 4.338） |
| 任务运行装配面与生命周期钩子（任务会话系统提示词追加任务简报/工作目录段〔透镜 task_brief/task_workdir〕；任务目录 resolveWorkRoot 首位优先〔verify 目录与外部后端 Cwd 同取〕；chat.Service.RunObserver 钩子+TaskRunObserver+启动对账） | REQ-637-6740 | M445-6740 | ✅ | chat 端到端单测+隔离实例真机冒烟 76/0 smoke/req637/ |
| 执行期超时统一入口+连接器周期探测 | 51 号 W6 | — | ⏳ 需求池观察条目 | — |

## 四、体检结论归档（51 号 → 指针）

> 51 号 Harness 体检 12 项结论（P-H1~6/A-H1~6）**已全部吸收**：✅ 项由 REQ-224/231/232 交付承载（M52~M59），余项现役于上方 §三（REQ-225/REQ-206/W6 行）与 §五。逐项归并表原文见 git 历史（2026-11-01 整理轮指针化，纪律 8——现状区不留过程档案）。

## 五、开放问题与诚实边界

1. **MCP 无官方标注保守全审**——readOnlyHint=true 免审/false 全审（REQ-392/M188 已交付）；无标注或显式 false 维持全审；装配侧已对 read_only 连接器摘除写工具。
2. **挂起超时仅在恢复重入时判定**——挂起中无后台时钟；SuspendedAt 随 checkpoint 持久化；旧状态缺失/不可解析时间戳不回溯（零值=不限），过期的定向批准同样拒绝。
3. **纯流式工具的人工审批尚不支持**——all/danger 档装配明确报错（包括列入豁免清单的纯流式工具）；完整流式审批协议后续独立演进。
4. **外部 CLI 后端旁路**——harness 配置全部不生效（侧板降维标注+保存校验已交付）；dsh 权限转审批活在 run 内非 checkpoint，平台审批的挂起超时/豁免语义对其不适用。
5. **装配预览不含本体 facade 与会话形态工具**——onto_* 随对话挂载、todo_write 仅会话内、文件原语按安全根；预览=能力面口径（端点响应诚实注记）。
6. **主机形态后台任务进程内存态**——job_output/job_status/job_kill 状态不落盘，平台重启后 lost 如实回执。
7. **verify 只做确定性闸门**——10s 超时 fail-closed；「失败自动回传模型迭代修复」循环不做。
8. **MCP 清单缓存 TTL 收敛**——60s（MCPTOOLS_TTL 可调），listChanged 长连接订阅不做。
9. **hook 在审批内层**——danger/all 档下命中 deny 规则的调用仍先挂起弹审批卡，批准后才被守卫拒绝（守卫不省审批）。
10. **沙箱世界会话范围＝agent 作用域**——容器内按 /run 请求重建内存会话，只携带本体挂载/本体开关（任务简报与目录经请求体另传）；项目目录与会话级审批·技能覆盖不随请求下发。

## 六、维护约定

- 本档为 harness 域**新增演进的默认落点**：新 REQ 立项/交付后更新 §三能力表与 §五边界；**行为/机制变更同轮更新 §一 对应视图与 §二 组件小节**（纪律 7——现状叙述权威已自 docs/02 冻结区移交本档，只改这里）。
- 里程碑状态以 docs/02 §12 为权威，§三表只做域内速览；交付详录唯一家=需求档批节＋docs/20 验证行，本表行保持「一句话＋REQ/M＋验证指针」体量。
- 51 号体检已指针化（§四，原文 git 历史可查）；38 号保持历史档不动。
- 理论补充（五层模型、外部 harness 对比）继续沉淀 36/37/38 号体系，不在本档重复。
