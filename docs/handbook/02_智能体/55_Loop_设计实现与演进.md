---
module: 智能体
topic: Loop 域事实源（总体实现方案·组件机制·演进跟踪）
desc: 循环层技术沉淀——运行终态机/TurnLoop 轮间引擎/迭代治理/挂起恢复 checkpoint/steer·pause·redo/定时续跑/生命周期钩子/进度产物/usage 成本；总体方案＋代码地图＋REQ/M 映射＋开放问题；姊妹档 53 号 Harness/54 号 Context/56 号 Graph
req: [REQ-49, REQ-204, REQ-210, REQ-224, REQ-231, REQ-311, REQ-385, REQ-388, REQ-412, REQ-557, REQ-558, REQ-628, REQ-668]
docs: ["02 §6 五层总纲", "38 号 C 阶段", "51 号体检"]
synced: 2026-12-28
---

# Loop：设计、实现与演进（2026-10-01 沉淀，2026-12-28 总体方案补齐）

> **定位**：Loop 层（运行生命周期/迭代治理/挂起恢复/长任务推进/成本护栏）的域事实源——读完 §一 即可掌握本产品 Loop 层的整体实现方式，§二 为组件级细节。技术总纲历史形态见 `docs/02 §6 五层总纲`（2026-11-01 起冻结，现状叙述权威移交 handbook 00 导读＋53~56 五层域档）；需求以 docs/01 REQ-204 行为准。
> **层边界**：Loop 管「跑多久、断了怎么办、花了多少」——迭代上限与收尾、轮间推进引擎、checkpoint 挂起恢复、运行中介入（steer/pause/redo）、定时续跑、生命周期钩子、进度产物、usage 统计。**不归**：审批挂起的 gating 策略（→[53 号 Harness](53_Harness_设计实现与演进.md)——挂起**机制本身**〔checkpoint/interrupt_state/Resume 管线〕在本层承载）、历史与召回（→[54 号 Context](54_Context_设计实现与演进.md)）、编排（→[56 号 Graph](56_Graph_设计实现与演进.md)）。
> **文档地图**：38 号 C 阶段（Loop 最小闭环路线，历史档）、51 号体检（P-4 长任务可控断层残留→§四）、docs/20 S2.16 相邻行、docs/02 §12 M39/M52/M181/M365。

## 一、总体实现方案

### 1.1 定义与实现形态

Loop = 「跑多久、断了怎么办、花了多少」的一层。**实现形态＝三个支点的组合**（services/backend/）：

1. **循环本体交给框架，平台做治理面**——ReAct 迭代循环不在平台自研：单轮循环由 Eino ADK `ChatModelAgent`（MaxIterations）执行，轮间推进由 ADK `TurnLoop` 引擎执行（chat/turnloop.go 装配钩子），平台侧代码集中在**事件翻译**（runConsumer：ADK AgentEvent→平台事件＋落库）、**终态判定**（runFinalize 六分支单源）、**恢复编排**（Resume/ResumePaused 定向重入）。
2. **挂起＝持久化中断点**——工具层 `compose.StatefulInterrupt` → ADK 按 checkpoint id 存 gob 快照（SQLite，迁移 028）→ `handleInterrupted` 把挂起信息落 `conversation.interrupt_state`（会话级单槽）→ 发 `run.interrupted` → 用户决议经 `Resume` 携定向 `ResumeParams.Targets` 重入被中断的包装层（与 53 号审批共用此管线，53 管档位策略、本层管机制）。
3. **运行状态双轨**——易失状态在 `Service` 内存（cancels/running/loops/extApprovals/cpAnchors 七个并发表）；持久状态全落 DB：interrupt_state/pause_state（挂起与安全点）、todo_json＋todo_run_id（清单）、conversation_schedule（定时续跑）、checkpoint blob（ gob 快照）、message/run_event（事件与产物）、run_evaluation（评估档）。

**双引擎**：TurnLoop（默认开，`CHAT_TURNLOOP=0` 回滚旧 Runner 直跑）承接单 Agent 与协作路径；工作流 Runner 与外部 CLI 后端不经 TurnLoop（编排自有循环语义/独立适配器）。并发闸：同会话单运行（acquireRun，REQ-521）；运行 ctx 与 HTTP 请求解耦（Background＋30min，REQ-527）。

### 1.2 运行终态机

终态枚举单源（store/tasks.go，`knownRunReason` 校验）：`completed | interrupted | stopped | paused | verify_failed | max_iterations`；`error` 以 run.error 事件表达不入 reason 枚举。

```
Run ─ acquireRun 并发闸 ─ 分发（a2a→沙箱→外部 CLI→进程内）─ runOnce ─┬─ 正常收束 ─▶ runFinalize default 分支
   │   （verify_on_stop：失败=verify_failed 终态；通过=completed＋不变量检查）
   ├─ ErrExceedMaxIterations（三处捕获）─▶ loopguard 优雅收尾 ─▶ max_iterations（收尾失败→run.error）
   ├─ StatefulInterrupt（审批/ask_human/分歧裁决）─▶ checkpoint＋interrupt_state ─▶ interrupted
   ├─ Pause Push 到达安全点 ─▶ pause_state 落库 ─▶ paused
   ├─ ctx.Canceled（Stop/客户端断开）─▶ stopped
   └─ 其他框架级错误 ─▶ run.error
```

`runFinalize` 分支判定序：stopped → runErr(error) → interrupted → paused → maxIterHit → default(verify/completed)；前置步骤＝正文分段落库→finishData（elapsed/usage/usage_by_tool/usage_by_agent/finish_reason）→终态事件→不变量检查（tool.call/result 配对）。Resume/resumePaused 收尾走同一 runFinalize 但 `VerifyOnStop:false/InvariantCheck:false`（既有行为分叉如实保留，对齐口径随 REQ-388 C4 轮评估）。

### 1.3 一次运行的生命周期（Loop 介入点）

```
POST /api/conversations/{id}/runs ─▶ Service.Run
├─ acquireRun（并发闸）/ cpAnchors 清理（新 Run 回 runID 派生 checkpoint 键）
├─ 分发序：a2a 代理 → 沙箱 → 外部 CLI → 进程内 runOnce（详 53 号 §1.3）
└─ runOnce
   ├─ 装配与上下文组装（Harness/Context 域，53/54 号承载）
   ├─ run.started（含 max_iteration_effective 生效值透出）
   ├─ 执行：turnLoopEnabled 且非工作流 ─▶ runTurnLoop（每轮=模型调用→工具→轮界 flushTurnAssistant 落库）
   │        否则 ─▶ Runner.Run(WithCheckPointID)＋rc.consume
   │   中断/抢占/错误经 OnAgentEvents 汇入 runConsumer 标志位
   └─ runFinalize（§1.2 终态机）

支线：
  Resume(answer)：校验挂起态→清 interrupt_state→ResumeParams.Targets 定向→runTurnLoop/ResumeWithParams→runFinalize(false/false)
  ResumePaused：pause_state→instruction 落消息流→WithTodoRun(Inherit)→run.started resumed=paused＋run.resumed
  Steer(text)：插话落库→Push(WithPreempt(AnySafePoint))→steer.pushed→轮界消费 steer.applied
  Stop：取消 runCtx→context.Canceled→stopped；新消息遇旧挂起：abandonInterrupt（删 checkpoint＋清状态）
  定时：scheduler.fire→固定指令经 runConversation→cap 到达即摘（§2.5）
```

### 1.4 配置面与持久化

| 配置/状态 | 位置 | 语义 |
| --- | --- | --- |
| max_iteration | agent（侧板 Loop 页签） | ≤0 归一 25；生效值随 run.started/resume 透出 `max_iteration_effective` |
| CHAT_TURNLOOP | env | `=0` 回滚旧 Runner 直跑路径；默认 TurnLoop |
| delegate_async | agent（迁移 072） | 成员委派异步化开关（机制详 56 号） |
| conversation_schedule | DB 表（迁移 038） | interval 分钟［1, 10080］、max_runs ≤200（REQ-412 放宽，原 50）、固定续跑指令 |
| interrupt_state / pause_state | conversation 两独立列（迁移 086） | 挂起单槽 / pause 安全点——不复用同一列（Resume 强校验 TargetID） |
| checkpoint blob | checkpoint 表（迁移 028） | ADK gob 快照；键=`ckpt_<runID>`（恢复链锚点覆盖） |
| todo_json / todo_run_id | conversation（迁移 099） | 清单本体＋归属运行（按轮封存） |
| run_evaluation | DB 表（迁移 089） | C4 评估档 |

### 1.5 设计原则

1. **循环本体框架化**——平台不自研 ReAct 循环；治理面（上限/收尾/恢复/介入/观测）是平台价值所在。
2. **挂起即持久化**——中断点随 checkpoint 落库，重启可恢复；不用轮询等待。
3. **产物即刷**——TurnLoop 轮界每轮落库（长任务有界增量），用户随时看到部分产出。
4. **终态单源＋诚实分档**——runFinalize 六分支一处判定；degraded completion（max_iterations 收尾）如实独立 reason、不走 verify/不变量。
5. **干预在安全点**——steer/pause 均经 Push 抢占到达轮界安全点生效，不打断模型调用中段。
6. **成本可视**——usage 差值结算并行均摊，run 级/工具级/成员级三维度透出。

## 二、组件机制详解

### 2.1 迭代治理与优雅收尾（loopguard.go）

- MaxIterations 经 `normalizeMaxIter` 归一（≤0→25），create 兜底；生效值随 run.started/resume 透出（REQ-311 A4）。
- `ErrExceedMaxIterations` 三处捕获（consume 错误分支×2＋TurnLoop exit）→ 一次**无工具收尾调用**：输入＝`buildRunContext` 全量历史＋user 角色收尾指令，90s 超时；`wrapUpModel` 为注入缝（生产=buildModel，单测注桩）；产出经 message.delta 流出＋独立 assistant 落库；`run.warning max_iterations_reached`（继续=提高上限或开新会话指引）；终态 `run.finished reason=max_iterations`。收尾失败回落 run.error（不吞错）。该路径不走 verify/不变量——degraded completion 非 completed 语义。

### 2.2 TurnLoop 轮间推进引擎（turnloop.go，REQ-385/M181）

- **GenInput**：首轮给装配好的 histMsgs；steer 轮 `buildRunContext` 全量重建（插话已落库；不重跑召回——召回上下文靠 REQ-516 注入落库续轮可见）。
- **GenResume**：透传 ResumeParams（挂起答复定向恢复，与 Runner.ResumeWithParams 同构）。
- **PrepareAgent**：每轮返回裸 Agent（rt.Agent）；队列含 steer 条目时发 `steer.applied`。
- **OnAgentEvents**：事件接 `rc.consume` 翻译；Preempted 分支二分——pause 标志置位→落 pause_state＋`run.paused`＋`Loop.Stop()`；否则复位 stopped 标志＋`run.preempted`（插话抢占比停止优先）。
- **轮界产物即刷**：`flushTurnAssistant` 每轮 InsertMessage＋清缓冲——长任务有界增量，重启/断线不丢已完成轮次。
- **退出映射**：CancelError→stopped；业务中断→interrupted；ErrExceedMaxIterations→max_iterations；其他框架级→run.error；checkpoint 写失败降级 run.warning 非终态；未消费 steer→run.warning（pause 条目不计）。

### 2.3 挂起-恢复（checkpoint 管线）

- `handleInterrupted`：root-cause InterruptCtx 选择→按载荷分派 kind（`conflict`〔分歧裁决卡〕/`ask_human`〔自由答复〕/`approval`〔工具审批〕；未知形态兜底 ask_human）→interrupt_state 落库＋state.changed＋`run.interrupted`（前端渲染对应卡）。
- checkpoint 键：`ckpt_<runID>`；**恢复链锚点 cpAnchors**——Resume 后再次挂起时沿用锚点 id 覆盖快照，防第二次恢复 checkpoint 不存在（REQ-214 顺修）；Resume 执行前登记、新 Run 清除。
- `Resume`：强校验挂起态→清 interrupt_state→`ResumeParams.Targets{TargetID: answer}` 定向→TurnLoop 路带 checkpointID 重入/旧路 ResumeWithParams。
- `abandonInterrupt`：新消息运行时遇旧挂起→删 checkpoint＋清状态＋run.warning（审批卡失效语义）。
- 存储：`NewStoreCheckPointStore`（迁移 028，SQLite blob=gob）；mem 版仅测试。

### 2.4 运行中介入（steer / pause / redo，REQ-558/M365）

- **steer**：`Steer` 插话先落库→`Push(WithPreempt(AnySafePoint))`→`steer.pushed`（preempt/late note）；下轮 PrepareAgent 消费发 `steer.applied`；抢占到达发 `run.preempted`。API 无运行时 409。对比窗格多路不提供插话（语义单路）。
- **pause**：`Pause` 置位＋Push pause 条目→安全点落 pause_state（`{"checkpoint_id","run_id","paused_at"}`）＋`run.paused`；到达过晚复位返 false。`ResumePaused`：无答复恢复——instruction 落消息流＋`run.started resumed=paused`＋`run.resumed`＋清单按续跑继承。
- **redo**：消息锚点 `DeleteMessagesAfter` 重发＋`redo.anchored`＋复用常规运行入口；产物预览端点 CSP `sandbox allow-scripts`。

### 2.5 定时续跑（api/scheduler.go）

- 表 conversation_schedule（迁移 038，与事件契约 schema_version 同轮落库——调度状态出进程入 DB，重启失效诚实边界闭合）。
- 校验：interval 分钟 ∈［1, 10080］（周期化上限 7 天，REQ-412/M208——覆盖小时/天/周粒度；cron 表达式不引入）、max_runs ≤200（原 50 为一次性口径）。
- 循环：`load()` 重启装配＋超 cap 残留行清理→逐分钟扫描→fire（活跃会话跳过、单次 10min 超时）→done 计数到达 cap 即摘。续跑指令固定文案（按清单推进一个有界增量；无清单推进一小步并汇报）；清单按 WithTodoInherit 继承。

### 2.6 生命周期钩子与任务联动（runobserver.go，REQ-637-6740/M445）

- 接口 `OnRunStarted/OnRunTerminal`；分发点=emitAndRecord（run.started/终态）；panic recover 不影响主链；未知 reason 按 error 处理；`RecordRunError` 补记运行前失败（并发闸/装配/落库失败也可见）。
- `TaskRunObserver` 终态→任务状态转移（转移表在 store.NextStatus）：interrupted 细分等回答/等审批/等裁决；completed 且有后台委派不转移；verify_failed/max_iterations→待确认交付；error→失败；stopped/paused→待开始。计划驱动父任务 planHold 闸；交付卡按 `<deliverable>` 末块协议落 task.deliverable。
- `ReconcileOnStart`：重启后「进行中」任务回「待开始」对账。

### 2.7 进度产物与成本护栏

- **todo 清单**：todo_write 落 conversation.todo_json＋todo_run_id 归属（按轮封存：新用户轮不继承上一轮、续跑沿用，REQ-668）；`todo.md` 导出端点；`todonote.go` 上下文回注——续跑/本轮=全文，新用户轮=未收尾 ≤10 项（标题 ≤120 字符），不落库。
- **交付块协议**（deliverable.go）：`<deliverable>` 末块协议——摘要 ≤2000 字符/清单 ≤50 条/回退摘要 ≤500；由 TaskRunObserver 落 task.deliverable（交付卡数据源）。
- **usage**：`settleUsageDelta` 快照差值结算（并行调用均摊、余数归首个）；run.finished 携 prompt/completion/total＋usage_by_tool＋usage_by_agent（协作过程账本，REQ-557/M364）；`GET /api/stats/usage` group_by=model|agent|project|conversation|member（REQ-49 池兑现）＋run metrics 端点。诚实边界：近似归因/嵌套调用量归 root/子会话独立记账/指标不评分。

### 2.8 可观测

- obsHandler（REQ-453）：debug level>0 激活，model/tool 计时与错误落 obs.timing；debugModel（model.step）level≥2 附全文、默认不落库。
- 事件名常量单源 event_names.go（run.preempted/steer.pushed/steer.applied/run.paused/run.resumed/redo.anchored/conflict.* 等；connection.lost 为前端合成）。

## 三、实现现状（已交付能力表）

| 能力 | REQ | 里程碑 | 状态 | 验证 |
| --- | --- | --- | --- | --- |
| C1 持久化 checkpoint/C2 todo.md 导出/C5 定时续跑/C6 usage 统计 | REQ-204 | M39 | ✅（核心四项） | 真机 9/9；多轮审批跨重启 SQLite 回归（TurnLoop 开/关） |
| C5 定时续跑周期化（interval ≤7 天/max_runs 200/cron 不引入固定分钟间隔） | REQ-412 | M208 | ✅ | 校验单测+调度回归 |
| C5 调度持久化（重启失效收口：迁移 038+DB 往返） | REQ-224 | M52 | ✅ | 迁移+DB 往返 |
| 挂起超时自动 deny（判定=恢复重入时；机制详 53 号 §2.3） | REQ-231③ | M58 | ✅ | 真机 danger 链 |
| 运行生命周期 pause/redo（安全点挂起 pause_state 独立列迁移 086/无答复恢复 ResumePaused/消息锚点 redo 重发/CSP 产物预览） | REQ-558 | M365 | ✅ | pause e2e+两次暂停跨重启恢复回归 |
| Loop 页签（五层视角） | REQ-219 | M50 | ✅ | headless 16/16 |
| 迭代进度与生效值透出（run.started/resume max_iteration_effective+头部迭代 k/N chip+TraceDrawer 迭代 ≤N） | REQ-311 A4 | M115 | ✅ | API 生效上限断言+UI chip smoke/req311/ |
| C3 LongRun 有界增量（TurnLoop 引擎接入主链+轮界产物即刷持久化+主会话 steer=Push 抢占+delegate 底盘汇流〔委派机制详 56 号〕） | REQ-385 | M181 | ✅（2026-10-29 专项重构轮） | chat 单测+真机；chat 包 -race 全绿基线 |
| C4 Evaluator 评估器（agenteval.EvaluateRun 复用 Judge 三维 rubric+POST/GET …/runs/{run_id}/evaluate·evaluations+迁移 089 run_evaluation+TraceDrawer 终态评估钮；输入=message 末轮 goal/answer 快照+run_event 工具轨迹双源） | REQ-204→REQ-388 | M387 | ✅（2026-11-01） | agenteval/evalrun.go+handlers_evalrun.go |
| 协作过程账本（run.finished usage_by_agent 成员归属+tool.call/result·审批·hook 事件 agent 字段+runmetrics 三聚合〔参与度/介入频次/决议比〕+usage group_by=member） | REQ-557 | M364 | ✅ | runmetrics 单测+UI 指标段 |
| 迭代上限优雅收尾（ErrExceedMaxIterations 三处捕获→一次无工具收尾调用〔全量历史+收尾指令，90s 上限〕→独立 assistant 落库+run.finished reason=max_iterations+run.warning 继续指引；收尾失败回落 run.error；不走 verify/不变量） | REQ-628-3f9a② | M436-3f9a | ✅（2026-12-01） | chat/loopguard.go+单测 2 组；多步集回归位 |
| 运行并发闸（同会话单运行：双运行覆盖 cancels/TurnLoop 句柄同键覆盖两风险收口） | REQ-521 | M328 | ✅ | 并发单测 |
| 任务清单按轮封存+回注（机制详 53 号 §1.3/§三 REQ-668 行） | REQ-668 | M478-79d0 | ✅ | 详见 53 号同行验证 |

## 四、体检结论归档（39 号 P-4 → 指针）

> 39 号「长任务可控断层」驱动 REQ-204/M39 交付（39 号 2026-10-01 清理，结论归档 00 号）；C3/C4 后置项已由 REQ-385/M181、REQ-388/M387 兑现闭环，评估沿革见 git 历史（纪律 8——现状区不留过程档案）。

## 五、开放问题与诚实边界

1. **挂起触达缺失**——审批/追问挂起无主动提醒通道（REQ-395 📋 M191：桌面客户端推送打通）；超时自动 deny 已有，触达随 REQ-395 落地。
2. **abandon 语义单一**——仅新消息触发放弃挂起；显式「放弃本次挂起」按钮列观察项。
3. **checkpoint 恢复完成侧清理点未见**——chat 包内仅 abandonInterrupt 一处 Delete；恢复成功侧删除点未确认，存量 checkpoint 行可能残留（观察项，待核实后立项清理或确认由框架侧承载）。
4. **steer 轮界重建不重跑召回**——插话轮历史全量重建但不重新执行检索链；token 级运行中中断不支持（干预粒度=轮界安全点）。
5. **TurnLoop 不覆盖工作流与外部 CLI**——工作流 Runner 编排自有循环语义；外部 CLI 一次 Run=一进程一会话一轮（53 号 §2.7）；对比窗格多路不提供插话。
6. **Resume 收尾不走 verify/不变量**——既有行为分叉如实保留（对齐口径随 REQ-388 C4 轮评估），Resume 轮的 verify背压缺位。
7. **usage 归因近似**——并行工具调用均摊、嵌套调用量归 root、子会话独立记账、指标不评分（REQ-557 交付诚实边界）。

## 六、维护约定

- 本档为 Loop 域**新增演进的默认落点**：新 REQ 立项/交付后更新 §三能力表与 §五边界；**行为/机制变更同轮更新 §一 对应视图与 §二 组件小节**（纪律 7——现状叙述权威已自 docs/02 冻结区移交本档，只改这里）。
- 里程碑状态以 docs/02 §12 为权威，§三表只做域内速览；交付详录唯一家=需求档批节＋docs/20 验证行。
- 理论补充（ReAct 循环/LongRun/Evaluator 范式）沉淀 37/38 号体系，不在本档重复。
