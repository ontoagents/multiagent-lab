---
module: 智能体
topic: Graph 域事实源（总体实现方案·组件机制·演进跟踪）
desc: 协作层技术沉淀——装配分发七形态/委派四通道（同步·后台异步·A2A·CLI）/静态工作流三模式与 HITL/dag 动态工作流（库层交付·装配集成未闭合）/plan_execute 双形态/@ 点名/分歧裁决/交付协议；总体方案＋代码地图＋REQ/M 映射＋开放问题；姊妹档 53 号 Harness/54 号 Context/55 号 Loop
req: [REQ-33, REQ-205, REQ-208, REQ-319, REQ-389, REQ-416, REQ-426, REQ-427, REQ-429, REQ-430, REQ-455, REQ-552, REQ-553, REQ-562, REQ-623, REQ-639, REQ-642, REQ-659]
docs: ["02 §6 五层总纲", "02 §6.4 多 Agent 装配", "38 号 D 阶段", "39 号 E2", "44 号 Eino 分析", "113 号统一方案"]
synced: 2026-12-28
---

# Graph：设计、实现与演进（2026-10-01 沉淀，2026-12-28 总体方案补齐）

> **定位**：Graph 层（多智能体协作编排）的域事实源——读完 §一 即可掌握本产品 Graph 层的整体实现方式，§二 为组件级细节。技术总纲历史形态见 `docs/02 §6 五层总纲`+§6.4（2026-11-01 起冻结，现状叙述权威移交 handbook 00 导读＋53~56 五层域档）；需求以 docs/01 REQ-205/REQ-33 行为准。
> **层边界**：Graph 管「多个智能体怎么组队与流转」——协作形态装配、委派通道、工作流编排、分歧裁决、交付协议。**不归**：单 agent 内的审批/hooks（→[53 号 Harness](53_Harness_设计实现与演进.md)）、迭代与挂起恢复机制（→[55 号 Loop](55_Loop_设计实现与演进.md)）。
> **文档地图**：38 号 D 阶段（历史档）、39 号 E2（并入 REQ-208 扩注）、44 号 Eino 深度分析（44 号定案 transfer=NOT RECOMMENDED）、[113 号](docs/research/02_智能体/08_调研预研/方案与设计分析/113_动态工作流统一实现方案_20261031.md)（WF 批归一拍板）、[107 号](docs/research/02_智能体/107_多智能体结构化协作演进方案.md)（结构化协作批底稿）。

## 一、总体实现方案

### 1.1 定义与实现形态

Graph = 「多个智能体怎么组队与流转」的一层。**实现形态＝三个支点的组合**（services/backend/）：

1. **描述即路由的委派语义**——不做中心路由器：成员经 `buildOne` 全量装配（各自模型/工具/技能/指令）后包装为 ADK `AgentTool`（function name=成员名），协调者按成员 description 自主决定何时委派给谁；`ExternalMemberProfile`（REQ-429）把 A2A 卡片/CLI 探测能力矩阵注入成员画像强化该语义。委派韧性三件套（REQ-319）：错误降级回喂、per-member 超时、`subagent.delegate` 委派单事件。
2. **装配期拓扑一次定型**——`Assemble` 按会话 scope 分发：项目会话经 `assembleProjectConv` 按 `collab_mode × workflow_mode × mentions` 分发到七种协作形态（§1.3）；运行期不再改变拓扑， intervene（steer/pause）走轮界安全点（55 号承载）。
3. **子会话机制承载异步与外部**——后台委派（DelegateManager）为每个委派建独立子会话（scope=agent）跑完整 run 管线，与主会话 TurnLoop 经 OnParentIdle 汇流；外部成员（A2A/CLI）经 `external.audit`＋`subagent.delegate` 转译进统一过程面（REQ-428），审批档经 REQ-427 与内部成员拉齐。

**代码分布**：协作装配族独立成件 `collab_assembly.go`（REQ-676-ff89/M486-ff89 分域归位后——协作形态分发/成员装配/外部成员/委派上下文，与 Harness/提示词域文件级分离）；委派独立成件（delegatetool.go/delegate_bg.go/delegate_tools.go）；dag 动态工作流在**独立纯库** `internal/workflow/`（八文件，chat 不 import——装配集成未闭合，§五.1）；分层编排器在 `orchestrator_tools.go`（仅顶层任务会话挂载）。

### 1.2 总体结构

```
会话 ──scope?──▶ 单 Agent 会话：assembleSingle（无编排，53 号域）
                项目会话：assembleProjectConv ──分发──▶ 七形态（§1.3）
                            │ @ 点名优先于工作流模式
                            ├─ 成员：buildOne 全量装配 → AgentTool/子代理/工作流节点
                            ├─ 外部成员：A2A 卡片协商 / CLI 推理后端注册 → external.audit 转译
                            └─ 后台委派：delegate_async 成员 → DelegateManager 子会话
运行期 ─▶ EmitInternalEvents 子事件流出 ─▶ trackAgent 推导 subagent.enter/exit + workflow.node
       ─▶ agentRef 成员归属标注（tool.call/result/审批事件带 agent 字段）
交付 ─▶ <deliverable> 末块协议 → task.deliverable（交付卡）；分歧 → submit_review → conflict_review 裁决单
```

### 1.3 协作形态目录（装配分发七形态）

| 形态 | 进入条件（按判定序） | 执行体 | 过程面 |
| --- | --- | --- | --- |
| @ 点名（mention） | collab_mode=mention 或带 @ 目标（显式点名优先于工作流） | 1 成员=single 同管线；多人=`adk.NewSequentialAgent`（mention_sequential） | 常规事件 |
| plan_execute（prebuilt，**冻结**） | workflow_mode=plan_execute 且有执行器 | 协调者模型建 Planner/Replanner＋首个成员为执行器（REQ-455） | workflow.node＋常规 |
| sequential / parallel / loop | workflow_mode 三值（节点=协调者首位＋其余按名稳定序） | adk NewSequential/Parallel/LoopAgent（loop `MaxIterations: 3` 固定） | workflow.node（phase=index/total） |
| dag | workflow_mode=dag | **诚实降级 free＋告警**——库层已交付、装配集成未闭合（§五.1） | run.warning |
| agent_as_tool（**缺省推荐**） | collab_mode 缺省 | 协调者＋成员 AgentTool | subagent.enter/exit＋subagent.delegate |
| transfer（对照，NOT RECOMMENDED） | collab_mode=transfer | `adk.SetSubAgents` 转移面（官方口径：全上下文共享未证优于 AgentTool 组合；侧板黄色风险标注） | subagent.enter via=transfer |
| single | 仅 1 成员强制退化 | 单 Agent | 常规 |

### 1.4 成员委派四通道

| 通道 | 载体 | 超时 | 失败语义 | 过程面 |
| --- | --- | --- | --- | --- |
| 同步 AgentTool | `newDelegateTool` 包装（delegatetool.go） | per-member `delegate_timeout_seconds`（迁移 049；0=不限） | 错误降级回喂 `{error:member_failed}`＋run.warning；中断类（审批/ask_human）原样穿透保挂起语义 | `subagent.delegate{channel:internal,task 截 200}` |
| 后台异步（delegate_async，迁移 072） | DelegateManager 子会话（delegate_bg.go，表 conversation_delegate 迁移 056）＋六工具族（delegate_background/status/steer/collect/interrupt/continue） | `DelegateRunTimeout = 10min` | 收束判定互斥（TOCTOU 消除）；ctx 取消/Stop→stopped 留档；重启 `LoadOrphans` 孤儿 running→stopped 对账 | 六工具轮询＋`subagent.delegate{via:agent_as_tool_async,phase 五态}` |
| A2A 成员 | 连接器 kind=a2a：卡片协商（0.3/1.0 按 `A2A-Version`＋`supportedInterfaces`，REQ-659）＋卡地址多形态（REQ-675） | DelegateRunTimeout 上限 | REQ-319 同语义降级回喂 | `subagent.delegate{channel:a2a}`＋`external.audit`（history ≤20 条转译） |
| CLI 成员 | 连接器 kind=cli＋推理后端注册表（claude-code/opencode/aider/dsh 托管目录优先→PATH 兜底） | 子进程生命周期 | docker 三前置（可达/绑定目录/审批档 danger·all＋sandbox_image 必填）任一缺不装配 | `external.audit{channel:<cli>}`（stream-json result 行取最终文本） |

外部成员审批拉齐（REQ-427）：对话级覆盖＞Agent 级同序解析，danger/all 档委派调用均审（豁免清单/超时沿 ApprovalPolicy）。成员上下文供给（REQ-430）：`buildExtContext` 三源（项目文件清单 ≤30 条/KB 检索 topK 缺省 4/本体 guide 截 2000），失败降级空串；连接器 `context_injection=auto` 时按任务惰性取用（A2A 经 DecorateTask、CLI 任务前置）。

### 1.5 配置面

| 层级 | 字段 |
| --- | --- |
| 项目 | collab_mode（single/agent_as_tool/transfer/mention）、workflow_mode（free/sequential/parallel/loop/plan_execute/dag）、coordinator、成员表 project_agent、conflict_policy（迁移 085）、constraints、local_dir |
| Agent | delegate_timeout_seconds、delegate_async、tool_approval/approval_exempt/approval_timeout_hours（外部成员审批沿同族）、connectors（a2a/cli 成员载体） |
| 会话 | tool_approval 覆盖、enable_skills、task_id（任务绑定）、interrupt_state/pause_state（55 号承载） |
| 连接器 | config.context_injection、sandbox_mode/sandbox_image/cwd/task_prefix（CLI 沙箱）、poll_interval_seconds、backend |

### 1.6 设计原则

1. **描述即路由**——委派决策=协调者读成员 description 的自主行为；平台提供画像注入与韧性兜底，不做中心调度。
2. **装配期定型**——拓扑在 Assemble 一次确定；运行期干预只经安全点（轮界）。
3. **子会话隔离＝防火墙**——成员独立装配独立会话，协调者不可见子内部过程（仅 enter/exit＋结果）；这是特性不是缺陷，调试靠成员侧轨迹。
4. **外部成员同一过程面**——A2A/CLI 经转译进统一事件契约，治理面（审批/审计）与内部成员拉齐。
5. **官方口径如实注记**——workflow 三模式与 transfer 均带 ADK 官方 NOT RECOMMENDED 注记；agent_as_tool 为推荐缺省（17 号 LG-6）。
6. **库层先行、装配接线分离**——dag 的 schema/校验/Runner/快照在 `internal/workflow` 纯库交付（零 chat 依赖）；chat 装配集成留独立轮（REQ-552 边界，§五.1）。

## 二、组件机制详解

### 2.1 装配分发（assembleProjectConv）

分支判定序：Mentions 注入→GetProject→①mention（点名优先）→②未知 workflow_mode 告警按 free→③dag 降级 free 告警→④plan_execute（无执行器落穿 free）→⑤静态三模式→⑥collab 缺省 agent_as_tool→⑦仅 1 成员强制 single。任务绑定会话在 `Assemble` 层注入 sc.Task/TaskWorkDir/Upstream（上游交付摘要）。

### 2.2 同步委派与韧性（delegatetool.go）

成员 `buildOne` 全量装配→`adk.NewAgentTool`→`newDelegateTool` 三层包装：A3 委派单事件（member/channel/task）→A2 per-member 超时（context.WithTimeout）→A1 错误降级回喂＋run.warning。`isInterruptErr` 三重判定（adk.InterruptSignal/ExtractInterruptInfo/IsInterruptRerunError）保证审批挂起穿透委派边界。delegate_async 成员转 `asyncDelegateTool`：Start 失败降级同步，成功即返 delegate_id（父会话不可得回落同步并告警）。

### 2.3 后台异步委派（delegate_bg.go＋delegate_tools.go，REQ-208/385）

- DelegateManager：Start 建子会话（scope=agent）＋goroutine runLoop（每轮头 `TakeDelegateSteer` 轮界接续插话；收束判定与 Steer 同锁段互斥——REQ-522）；`Steer`/`Continue`（冷恢复）/`Interrupt`/`Collect`（取子会话末条 assistant）/`LoadOrphans`（重启对账）；结果摘要截 2000。
- 与主链汇流：StartRun 生产=`chat.Run` 同管线；`OnParentIdle`（api 侧 wakeTaskCoordinator）父会话空闲唤醒收割。
- 六工具归属守卫（ParentConversationID 不符拒绝）＋装配挂载条件 `a.Delegates != nil`（长任务建议告警）。

### 2.4 外部成员（a2a_member.go / cli_member.go / member_profile.go）

A2A：自环拦截→卡片协商（poll 版本缺省 2.0、streaming 取 capabilities）→执行壳 a2aMemberInvoke（delegate 单事件→10min 上限→external.audit 转译→REQ-319 降级）。CLI：注册表缺失不装配→docker 三前置→`context_injection=auto` 前置 ExtContext→external.audit。ACP 通用后端经 `SyncACPBackends` 注册（REQ-635）。`ExternalMemberProfile` 统一卡/探测/注册表三源为画像（描述即路由的注入面）；平台无成本计量如实标注。

### 2.5 静态工作流三模式与 HITL（REQ-205/M40）

逐成员 buildOne→adk 三原语（loop 上限固定 3）→`WorkflowMeta{Mode,Nodes}` 入 BuildResult；`workflow.node`（phase=started|completed 带 index/total）由 trackAgent 按 AgentName 推导；HITL 挂起节点标注 `interruptState.Node`（55 号 checkpoint 管线承载恢复）。官方 NOT RECOMMENDED 注记保留（agent_as_tool 仍为推荐缺省）。

### 2.6 dag 动态工作流（internal/workflow，REQ-562~569＋REQ-552）

**库层已交付**（纯库，chat 零 import）。schema 与校验：spec.go=schema（节点四类型 LLM/Tool/Gate/Delegate；上限 `MaxNodes=64/MaxEdges=256/VarMaxSize=8KB/VarTotalMaxSize=64KB`；Validate 环/悬空边/join 条件/变量类型四项＋TopoOrder）；gate.go=`GateMaxFeedback=2`＋四断言（contains/not_contains/equals/var_equals）；compose.go=LLM 拓扑合成＋`Fingerprint` 缓存＋连败降级 linearChain。
执行与快照：runner.go=`wf.node.started|completed|failed|skipped`＋`DefaultParallelLimit=4`＋`NodeRetries=1`＋条件边 `var:name==value`；snapshot.go=RunSnapshot/RerunFrom/ResumeInputs（迁移 087 workflow_run_snapshot）；plan.go=PlanAndExecute 三步链（Synthesize→Validate→Runner）。

**装配集成未闭合**：workflow_mode=dag 装配降级 free、PlanAndExecute 零生产调用、gate 人审仅 `waiting_approval` 占位事件、rerun 通道与计划确认卡端点未接（§五.1）。

### 2.7 plan_execute 双形态

①prebuilt（REQ-455/M251，**冻结**——演进终点被 dag 取代，REQ-567 冻结标注）：协调者模型建 Planner/Replanner（预置 prompt，不含协调者 instruction——诚实边界）＋首个成员执行器；②分层编排器（REQ-642/654/655）：顶层任务绑定会话挂载四工具（plan_propose〔阶段 ≤8/子任务 ≤8/gate∈{confirm,auto}〕/subtask_create〔只写前沿阶段＋乐观锁〕/subtask_list/deliverable_read）＋复用 ask_human；`OnPlanNodesAdded`→调度单入口 advancePlan 按就绪集推进；子任务绑定会话经 taskbrief 注入任务简报＋上游交付（task_upstream 随 run.started 留痕）。计划是节点的唯一来源（任务表不加列）。

### 2.8 @ 点名与分歧裁决

- @ 点名（REQ-623/M433）：`MentionTarget{AgentID,ExtName}` ctx 注入；文本兜底解析最长名优先；分散模式无点名拒绝、既有模式=直投增强（跳过协调者首轮路由）。
- 分歧裁决（REQ-553/M360）：工具点=submit_review 工具体内评估挂起；事件点=verify 收束后 `detectEventConflict` 落 pending 裁决单（conflict.detected）；挂起 `st.Kind=conflict`＋ConflictID 入 interrupt_state；resolve 端点 suspended 态复用 Resume、pending 态回注消息新运行（表 conflict_review 迁移 085）。

### 2.9 子智能体可观测与交付协议

`EmitInternalEvents` 统一开启→子事件沿 Runner 流带 AgentName 流出→`trackAgent` 推导 subagent.enter/exit（root 不发）＋workflow.node；`agentRef` 可变引用把当前成员标进 tool.call/result/审批/hook 事件（REQ-557，过程账本与泳道呈现的数据源）。交付协议（REQ-639/M323）：`<deliverable>` 末块协议取最后一个完整块（摘要 ≤2000/清单 ≤50/回退 ≤500；解析失败 structured=false 兜底）→TaskRunObserver 落 task.deliverable（交付卡；落库与消费详 55 号 §2.6/2.7）。

## 三、实现现状（已交付能力表）

| 能力 | REQ | 里程碑 | 状态 | 验证 |
| --- | --- | --- | --- | --- |
| 多成员装配（agent_as_tool+transfer 双轨，描述即路由） | REQ-33/124 | M5 起 | ✅ | 多智能体项目会话 |
| subagent 嵌套事件与轨迹呈现 | REQ-117/217 | M17/M48 | ✅ | headless |
| 工作流编排三模式（sequential/parallel/loop〔上限 3〕/workflow.node/HITL 节点/回放条带；官方口径注记） | REQ-205 | M40 | ✅（2026-10-23） | 装配单测+headless 10/10 smoke/req205/ |
| transfer 治理＋后台委派底盘（transfer 保留对照+风险标注；DelegateManager+六工具+冷恢复） | REQ-208 | M42 | ✅（2026-10-23） | chat 单测 5 组 |
| 委派韧性（错误降级回喂〔中断穿透〕/per-member 超时迁移 049/subagent.delegate 委派单事件） | REQ-319 | M121 | ✅ | 真机 E2E 协调者改道自愈 8/8+UI 6/6 smoke/req319/ |
| 委派感知最小面（五泳道时序条+委派徽标+成员聚合统计） | REQ-311 A5 | M115 | ✅ | UI 五泳道 smoke/req311/ |
| Graph 页签退役（agent 级零配置项，编排配置归项目 CollabView） | REQ-251 | M73 | ✅ | headless |
| 后台委派汇流（delegate_async 开关迁移 072+TurnLoop 汇流+steer 抢占；引擎详 55 号） | REQ-385 | M181 | ✅ | chat 单测+真机；-race 基线 |
| plan_execute prebuilt（Planner/Replanner+执行器；冻结注记随 REQ-567） | REQ-455 | M251 | ✅ | 装配单测 |
| A2A 委派客户端（外部成员进 agent_as_tool 协作面：真握手+tasks 轮询+artifacts 回传+REQ-319 降级） | REQ-416 | M212 | ✅ | 真机混合模板 |
| CLI 智能体成员通道（kind=cli 握手+推理后端子进程复用+task_prefix/cwd） | REQ-426 | M222 | ✅ | cli-probe 落 card |
| 外部成员治理拉齐（审批档均审+CLI docker 沙箱三前置+凭据加密） | REQ-427 | M223 | ✅ | 三前置闸门单测 |
| 成员画像（A2A 卡+CLI 探测+注册表统一注入委派决策） | REQ-429 | M225 | ✅ | 画像单测 |
| 外部成员规格两轨单源（A2A/CLI spec 归一） | REQ-446 | M242 | ✅ | 装配单测 |
| 成员上下文三源注入（项目文件清单/KB 检索/本体概念；默认关、外发显式确认） | REQ-430 | M226 | ✅ | 降级链单测 |
| @ 点名定向路由＋mention 分散模式 | REQ-623-4371 | M433-4371 | ✅（2026-11-10） | API/UI 冒烟 |
| 分歧裁决（submit_review 工具点+事件点双评估/conflict_review 裁决单/resolve 复用 Resume） | REQ-553 | M360 | ✅ | 裁决链真机 |
| 交付块协议＋交付卡（`<deliverable>` 末块协议/上限兜底/task.deliverable 单槽） | REQ-639/640 | M371/M372 | ✅ | 解析单测+UI 卡 |
| 动态工作流库层（WF-①~⑧：schema 校验/节点事件/门禁断言/快照 rerun/拓扑合成/变量表/预览/白名单）＋dag 计划管线（PlanAndExecute 三步链）——组件机制详 §2.6 | REQ-562~569＋REQ-552 | M369~M377 | ✅（2026-11-01 收官）——**装配执行链集成未闭合**（§五.1） | workflow 包单测全量+API 冒烟 |
| 分层任务编排（计划结构/编排器四工具/阶段门与唤醒/依赖调度 advancePlan/上游产流） | REQ-642/654/655 | M450/462/463 | ✅（2026-12-05/12） | api 单测+任务板走查（20 号 4.313/4.322） |
| A2A 0.3/1.0 双版本协商＋卡地址多形态（显式直用+well-known 优先+变体回退） | REQ-659/675 | M467/M485 | ✅ | 协商单测+真机（20 号 4.352） |
| D2 图状态实验端点（api/graphstate；非装配链） | REQ-389 | M185 | ✅（实验） | 端点冒烟；伴生图承载运行状态=远期分支（§五.6） |

## 四、体检结论归档（39 号 P-3/A-3 → 指针）

> 39 号「编排语义弱、三岔无路标」驱动 REQ-205/208 落位（39 号 2026-10-01 清理，结论归档 00 号）；「同步阻塞」断层由 REQ-385/M181 兑现闭环，评估沿革见 git 历史（纪律 8）。

## 五、开放问题与诚实边界

1. **dag 装配执行链集成未闭合**（REQ-552 余项）——三实锤：workflow_mode=dag 装配仍降级 free＋告警（collab_assembly.go assembleProject dag 分支）；`workflow.PlanAndExecute` 零生产调用方（仅单测）；gate 人审仅 `waiting_approval` 占位事件（wf/runner.go:207，审批接线随装配层）。rerun 通道/恢复端点与 dag 计划确认卡端点同样未接（迁移 087 头注；PreviewOf 无消费方）。库层与接线分离是既定路线（113 号归一轮），非缺陷。
2. **transfer 双轨保留对照**——官方 NOT RECOMMENDED（全上下文共享未证优于 AgentTool 组合，eino v0.9.19 复核仍成立）；侧板黄色风险标注，新场景引导走 agent_as_tool；不迁移不删除。
3. **子智能体上下文隔离＝防火墙**——协调者不可见子内部过程（仅 enter/exit＋末条结果）；调试依赖成员侧轨迹。
4. **agent 级 Graph 配置入口未设**——成员/协作/工作流均在项目侧配置（agent 侧板入口已随 REQ-251 退役）；dag 正式接线时再评估是否立配置入口。
5. **plan_execute 冻结与两义**——prebuilt 形态冻结（演进终点被 dag 取代）；预置 planner/replanner 不含协调者 instruction、执行器仅首个成员（其余暂不消费）；分层编排器为顶层任务会话专用面，两形态并存各有归属。
6. **D2 图状态远期**——实验端点已落；「todo 进度/协作状态以伴生图承载＋SPARQL 查运行状态」为远期实验分支（38 号差异化战略）。
7. **后台委派 steer＝轮界接续**——Eino Runner 无 mid-run 输入通道；委派插话在子会话轮界消费，非 token 级中断注入。
8. **外部成员过程保真**——A2A external.audit 转译 history ≤20 条、CLI 按 stream-json result 行取最终文本；中间过程保真度受协议通道限制；member_profile 无成本计量口径。

## 六、维护约定

- 本档为 Graph 域**新增演进的默认落点**：新 REQ 立项/交付后更新 §三能力表与 §五边界；**行为/机制变更同轮更新 §一 对应视图与 §二 组件小节**（纪律 7——现状叙述权威已自 docs/02 冻结区移交本档，只改这里）。
- 里程碑状态以 docs/02 §12 为权威，§三表只做域内速览；交付详录唯一家=需求档批节＋docs/20 验证行。
- 理论补充（多智能体范式/工作流选型）沉淀 37/38/44/112/113 号体系，不在本档重复。
