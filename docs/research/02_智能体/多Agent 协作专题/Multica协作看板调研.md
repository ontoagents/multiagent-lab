---
module: 智能体
topic: Multica 人机协作看板调研（多Agent 协作专题）
desc: Multica（人机混编任务看板，58.8k star）深度调研——领域模型（actor 多态/issue 状态机/run 队列解耦）、Squad leader 协作协议、daemon 执行面、模块化与可插拔架构的源码证据；对照本平台工作区给出借鉴面与「内核固定＋配置点＋扩展点」三层形态作答
synced: 2026-12-03
---

# Multica 协作看板调研：人机混编任务板的设计与可借鉴面

> 收录日期：2026-12-02（专题资料档）。来源：GitHub 仓库 [multica-ai/multica](https://github.com/multica-ai/multica) 与官方文档站当日实查＋浅克隆源码勘察（基底 commit 4e34fa28）。本档为 AI 辅助整理的调研分析件（开发者立项调研输入），非外部原件收录；文末附参考来源。
>
> 立题锚点：开发者 2026-12-02 提出——Multica 在「多智能体协助处理一件事」上做得好，要求调研落库；核心两问：①当前平台**工作区**（单智能体会话＋绑定目录）如何借鉴其形态，让多个 agent 像团队一样配合处理一件事；②团队管理、任务发布领取、开发流程这些相对独立的模块，是否应以**可插拔可定制**的形式提供服务。两问的作答见 §5/§6。
>
> **一句话定位**：Multica 验证了「把 agent 当队友」的正确打开方式不是再造一个编排引擎，而是**给协作一个共享的工作载体**——任务（issue）有状态机与生命周期、执行（run）有队列与留痕、编成（squad）有路由协议与护栏、注意力（inbox）有分级；平台只做「记录与协调」，执行留在用户自己的机器上。

---

## 1. 项目概况

| 维度 | 事实（2026-12-02 实查） |
| --- | --- |
| 定位 | 源码可见、可自托管的**人机混编共享任务看板**——把 Claude Code/Codex 等 agent CLI 与人类同事放进同一个工作区，像给同事派活一样把 issue 指派给 agent，agent 自主领取、汇报、提阻塞、交回评审 |
| 成熟度 | 58.8k star / 7.7k fork / ~7k commits / 每个工作日发布；1.2k open issues、1.1k PR——社区参与度极高；定位在 Linear/Jira 与 agent 编排工具（OpenHands/Devin）之间的空白带 |
| 技术栈 | Web=Next.js 16；桌面=Electron；移动=Expo；后端=Go（Chi+sqlc+gorilla/websocket）；库=PostgreSQL 17（pgcrypto+pg_trgm）；执行=本地 daemon spawn 各家 agent CLI；monorepo=pnpm+Turbo |
| 许可证 | Multica License（Apache 2.0 全文＋附加条件：托管服务/商业嵌入/品牌）；组织内自托管免费；自托管版每日一次匿名部署级遥测（DO_NOT_TRACK=1 可关） |
| 命名 | Mult**i**plexed **I**nformation and **C**omputing **A**gent——致敬 Multics 分时系统：「让用户复用系统的，如今既是人也是 agent」 |

## 2. 领域模型（schema 级事实）

基础 schema（migrations/001）至今 ~762 个迁移、~250 张表。核心设计决策：

### 2.1 actor 多态贯穿——「agent 是队友」在 schema 层强制

`assignee_type IN ('member','agent') + assignee_id`、`author_type`、`recipient_type`、`actor_type IN ('member','agent','system')`——issue 指派、评论作者、inbox 收件人、审计行为者全部是人/agent 双态多型。**不看板特判 agent：看板、指派选择器、@ 菜单对两种 actor 同一语义。**这是「像同事一样派活」的产品承诺落到数据模型的部分。

### 2.2 issue 与 run 解耦——工作单元 ≠ 执行记录

- **issue**（工作单元）：7 态状态机 `backlog/todo/in_progress/in_review/blocked/done/cancelled`（4 个生命周期类别）＋`acceptance_criteria JSONB`（验收标准一等字段）＋`context_refs JSONB`（上下文指针一等字段）＋parent_issue_id（子任务）＋issue_dependency（blocks/blocked_by/related）＋issue_blocker；
- **run**（执行记录）：`agent_task_queue` 独立表（queued/dispatched/running/completed/failed/cancelled），引用 agent＋issue；**run 完成 ≠ issue 完成**——一个 issue 随时间可产生多个 run，是否完成由 issue 状态决定；
- 自动流转仅两条：run 失败且无其他 run→`in_progress` 回滚 `todo`；关联 PR 全部合并→issue 进 workspace 选定状态（默认 `done`）。**开发流程闭环不在 daemon 里做门禁，而在「issue 状态纪律＋PR 合并事件」两层**（§3.4）。

### 2.3 squad：leader 必须是 agent 的编成实体

`squad.leader_id REFERENCES agent(id)`（RESTRICT）＋`squad_member` 多态（agent|member）＋每人一行 `role` 文本（角色描述）。细节见 §3.2。

### 2.4 其他值得记录的表设计

| 表族 | 设计要点 |
| --- | --- |
| `inbox_item` | severity 三级 `action_required/attention/info`＋已读/归档——注意力分级的直接实现（对照[场景设计档 §3.2](多agent协作场景设计.md) L0/L1/L2） |
| `task_usage` 族 | run 级用量＋hourly/daily 滚存＋dashboard 聚合＋dirty 标记——按 run/agent/issue 三粒度记账的完整账本族（对照 REQ-557 usage_by_agent） |
| `task_token` | 任务作用域凭据：daemon 注入 24h 上限的 `mat_` token，写入操作归属到对应 agent+任务——**子进程共享父任务身份但不可冒充用户** |
| `skill` 族 | skill/skill_file/skill_version/agent_skill——版本化＋多对多挂载（§3.6） |
| `autopilot` 族 | autopilot/trigger/run/rule_version/quota 五张表——触发器与配额独立建模（§3.6） |
| `issue_wakeup` | 「稍后回到该任务」的唤醒规则单列成表——触发面的一部分（§3.1） |

## 3. 协作机制深拆

### 3.1 触发方式谱系：七种入口，一条队列

指派（取得所有权）、@提及（求助不改指派）、快捷操作（预定义高频请求）、workflow 步骤（项目级流程化）、chat（不建 issue 直接问）、autopilot（cron/webhook 定期）、wakeup（带时间/等待事件回到已有 issue）。**全部收敛到同一任务队列**，由 daemon 认领。backlog 是「停车场」：进入 backlog 的任务即使有 agent 指派也不启动。

对本平台的镜像（2026-12-03 源码校订）：我们已有直聊/项目会话/@mention（REQ-623）/异步委派六件套，**定时也已有会话级形态**——对话级定时续跑（REQ-204/224/412，`api/scheduler.go`：每 N 分钟推进一次、落库重启续跑、1 分钟~7 天、≤200 次，刻意不引 cron 表达式）。缺的不是「定时」，而是**事件唤醒**（后台委派完成后协调者不被自动唤醒，见 §5.2 第 2 项）、任务级触发（触发即新建任务，而非固定指令续跑同一会话）与跨会话的触发器一览面；webhook 类仍受 REQ-432「无公网回调」约束——Multica 的幂等键去重/事件过滤/delivery 记录/90% 失败率自动熔断是未来若做事件接入的完整设计参照。

### 3.2 Squad leader 协作协议（团队管理的内核）

指派给 squad 不并跑全员——**先唤醒 leader**：为 leader 排队一个 run，向其 system prompt 追加三段内容（源码 `handler/squad_briefing.go` 硬编码）：

1. **Squad Operating Protocol**（系统段，不可编辑）：六职责有序列表——读 issue→**用 roster 中的精确 mention markdown @ 委托**（直接打 `@name` 不会触发任何人）→每轮必须 `multica squad activity <issue-id> <action|no_action|failed> --reason` 记录评估→**委托后立即停止**（leader 不亲自实现）→重触发时再评估（无事则 `no_action` 静默退出）→（仅当 issue 归属本 squad 时）负责父任务状态弧：指派轮移 `in_progress`，「派发成功不是完成」，目标达成才移 `in_review`；`done` 留给人类或 PR 合并；
2. **Squad Roster**：leader 自身＋每个成员一行，含精确 mention markdown；
3. **Squad Instructions**：自定义路由规则/升级策略。

**双协作模式**：`leader assigns`（默认，所有成员回复返回 leader 选下一步）vs `members hand off directly`（leader 只派第一步与处理异常，成员 @ 下一个成员直接接力）——后者带**交接护栏**：同样两人来回 3 轮、24h 内 20 次交接、成员 run 失败、回复未指定下一负责人——四种情况自动回到 leader。

**重触发与去重**：leader 被该 issue 上大多数后续评论自动唤醒（人类评论/成员进度/点名 leader→是；仅 @all→否；leader 自己的评论→否，防自触发）；若 leader 已有 queued/dispatched run，新触发不重复排队。

**与本项目同构面对照**：这与我们协调者-成员（agent_as_tool）同构，但实现路线相反——我们是**同进程子上下文委派**（协调者一次运行内工具调用），Multica 是**异步评论流协调**（leader 的一次 run 只发一条委托评论就结束，成员的 run 是独立任务，靠 @mention 事件驱动接力）。后者的价值：①协调者上下文极省（委托评论 2~3 句，「成员自己读 issue 全文」=上下文指针化的产品级实现，对照[场景设计档 §2.2](多agent协作场景设计.md)）；②协调者不是长驻进程，崩溃恢复=下次重触发；③全程留痕在 issue 时间线，人随时可插手——**「组内也是看板语义」**。

### 3.3 执行面：daemon/runtime 与 31 家 CLI 适配

- **架构原则**（官方原话）：「Multica records and coordinates the work; connected computers execute it」——控制面集中、数据面（代码/凭据/执行）留在用户机器，与[Hub 架构分析 §1.3](多智能体Hub架构分析.md)红线同口径；
- **协议**：daemon 持久 WS 连接＋服务端推送通知＋周期轮询兜底；15s 心跳；批量领取 5s 超时预算；`pkg/protocol` 能力协商位（`DaemonCapability*V1` 常量族）而非版本号——每个能力位注释都带事故编号佐证「版本判断不可靠」（MUL-5707：版本豁免的 dev build 恰好缺 worktree 实现，任务被就地执行覆写工作副本）；
- **并发预算**：单 daemon 默认 20 任务、单 agent 6 任务，实际取小——Scheduler 缺口（[场景设计档 §6](多agent协作场景设计.md)）的现成参数参照；
- **离线语义**：排队任务原地等待不迁移；进行中任务超 3h 重连宽限期才失败（`runtime_offline`）；daemon 重启重新注册并认领上次未干净结束的任务；
- **适配器组织**（源码 `server/pkg/agent/` 一家一文件）：claude.go/codex.go/dsh.go/zcode.go/opencode_acp.go…31 家手工适配器＋共享基建（stream_scanner/warm_pool/acp_session/mcp_config/task_env_file）——**同构于本项目 `internal/inference` Registry＋cliAdapter＋ACP 路线**（[02 档 §五](02_外部Agent协作实现方案.md)），双向印证该路线；差异在 Multica 另做每家差异矩阵文档（MCP/session resume/steering/skills 逐家标注）与 warm pool、自动更新等运营面。

### 3.4 开发流程闭环：review gate 的真实形态

「Nothing ships without a human saying so」的实现**不是运行时门禁**，而是三层组合：

1. agent 交付时把 issue 移 `in_review`（状态纪律）；
2. 代码走分支/PR，不直接进 main（Git 纪律）；
3. PR 全合并→自动移 `done`（Git 事件回写 issue）＋workspace 可配 PR 自动化（issue_pr_automation）。

配合执行留痕（run 内每次工具调用时间线可回放）、steer（运行中插话进当前 turn）、按 run/agent/issue 成本统计，构成「review the work itself, not status theatre」的评审体验。对照本项目（2026-12-03 校订）：REQ-553 submit_review＋审批闸门已覆盖人审卡点；`run.finished` 载荷现只有 reason/elapsed_ms/usage（`chat/runner.go` finishData），**无「交付摘要／产物／未完成项」结构化字段**——「这次交付了什么、什么没验证」只能读末条助手消息；缺的是交付的结构化承载与「待确认」态，「PR/分支事件回写」在单机无公网场景需以本地 Git 事件替代。

### 3.5 安全模型：与我们相反的路线（诚实对照）

Multica **默认无沙箱**、审批提示**自动应答**（Codex `danger-full-access`、Claude Code `bypassPermissions`），官方立场「Treat every run as unsandboxed, put the boundary outside the daemon」——边界靠部署形态（专用 Unix 用户→容器→VM）＋任务作用域 token＋每 run 独立工作目录。这是**编码团队看板**的取舍；本平台是专业个人助手，**审批闸门是核心治理面**（审批三件套/三前置/受信控制器），REQ-633 external_fs_access 的双标注定位不变——**此路线不照抄**，但其「把边界放在 daemon 之外」的表述与我们的审批档＋凭据不进 LLM 上下文（REQ-427）殊途同归：平台进程内不做安全边界，边界在治理层。

### 3.6 沉淀面：Skills 与 Autopilots

- **Skill**＝工作区级可复用工作方法（SKILL.md＋辅助文件，单文件 1MiB/包 8MiB 限制），多对多挂载到 agent、按 agent 启停，agent 按描述自行决定加载；四种创建路径（手写/本地导入/URL 导入/从运行时复制）；**交付回执**机制（task_context_receipt：本次 run 实际收到哪些 skill、verified/not verified/not delivered 三态）——流程沉淀（[场景设计档 §4.1](多agent协作场景设计.md)）的可观测性补强点：**我们装配了技能但没有「本次 run 到底带上了哪些技能文件」的回执面**；
- **Autopilot**＝Runbook（目标/背景/约束/步骤）＋Assignee（agent 或 squad）＋Triggers（多 cron 带 IANA 时区/webhook 带事件过滤与 payload 条件）＋执行模式（create issue→留协作痕迹 / run only→无 issue 后台跑）；delivery 记录全量留存可重放，幂等键防重复，90% 失败率自动熔断暂停——定期任务触发器化（场景档 §4.1 第三行）的完整产品参照。

## 4. 工程纪律摘录（对本项目 REQ 交付的直接参考）

源码注释暴露的内部纪律，条条可映射到我们的交付风格：

| 纪律 | 源码证据 | 对应启发 |
| --- | --- | --- |
| **协议文本单点化** | no_action 规则曾存在四份且已漂移（MUL-6622/MUL-6984）——收敛到 squad_briefing.go 单一 const，「改这里就改完了，别在别处复述」 | REQ-632 平台基础提示词的版本治理：同一纪律**只活在一处**，其余面引用不复述 |
| **维护者注释不进提示词** | 「this const is sent to the model on every leader turn, so a note addressed to maintainers is tokens the leader pays for and cannot act on」 | 提示词内不写给人看的说明——每个字都是模型付费 token |
| **单一词汇表 leaf 包** | `internal/dispatch`：准入门控结果 ReasonCode 全平台一份（MUL-4525），service 层决策、handler 层序列化共用，「never reverse-engineered from a human-readable failure string」 | 我们的事件名族（event_names.go）已是同思路；新增跨层状态语义时沿此先例建 leaf 包 |
| **能力位而非版本号** | DaemonCapability*V1 常量族＋事故注释 | 通用 ACP 后端（REQ-635）与 CLI 探测的能力声明可借鉴：报「能做什么」而非「什么版本」 |
| **可观测单漏斗** | claim 决策可观测（#8551）：每次 poll 决策经单一 funnel 计数，reason 语义「evidence-bounded」（no_visible_candidates ≠ no_tasks——空结果只证明「可见候选为空」，不证明「队列为空」） | run_event/审计面的语义纪律：失败原因如实标注证据边界，不过度推断 |

## 5. 对照分析：本平台工作区的借鉴面

当前「工作区」模块＝workspace 实体（绑定目录/默认 agent/知识库）＋scope=agent 单智能体会话（WorkspacePage.tsx）。要在工作区让多 agent 像团队一样处理一件事，对照既有能力（01/02 档）与场景档 §6 缺口清单：

### 5.1 已有对应——勿按空白前提重复建设

| Multica 机制 | 本平台已有 | 差异说明 |
| --- | --- | --- |
| squad leader 路由 | 协调者-成员 agent_as_tool（01 档 §3.1） | 同进程委派 vs 异步评论流——语义同构，路线不同 |
| @mention 触发 | REQ-623 项目会话 @ 定向路由＋mention 模式 | 已覆盖群聊语义 |
| in_review 人审卡点 | REQ-553 submit_review＋审批闸门 | 已覆盖，缺任务级状态承载 |
| 用量记账 | REQ-557 usage_by_agent＋runmetrics | 已覆盖 run/agent 粒度，缺任务粒度聚合 |
| 混合编成 | REQ-431 HybridTeamTemplate（本地＋CLI＋外部三色） | 编成面已成立 |
| 31 CLI 适配 | inference Registry＋cliAdapter＋通用 ACP（REQ-635） | 同构路线，双向印证 |
| leader 委托「不复述上下文」 | 上下文指针化理念（场景档 §2.2） | 理念已在，缺实体承载（§5.2 第 1 项） |

### 5.2 真缺口——按借鉴优先级排序（立项候选，未立项）

1. **任务实体化（issue 式任务单）**：本平台任务=会话消息/委派入参字符串（conversation_delegate 只覆盖异步委派对账）。缺一个独立的任务实体：状态机＋验收标准＋上下文指针＋依赖/blocker＋assignee 多态（member|agent）。这是「团队配合处理一件事」的**共享载体**——没有它，协作过程只能住在会话历史里，无法看板化、无法被多个 agent 先后接力、无法度量「这件事整体完成了没」。Multica 的 actor 多态 schema 与「run≠issue」解耦是直接可抄的模型（场景档 §2.2 任务单结构化的实体化落点，也是场景档 §6「Scheduler＋状态外置」缺口的第一块）。
2. **触发器面**（2026-12-03 校订：会话级定时续跑已有 REQ-204/224/412——后端 `api/scheduler.go`＋全局 `GET /api/schedules`＋前端 `ScheduleList`（挂设置页），勿按空白前提重做）：真缺口三项——①**事件唤醒**：后台委派完成后协调者不自动唤醒（`chat/delegate_bg.go` runLoop 收束只落库＋发事件，结果须协调者下次运行时主动 `delegate_collect`），「交给团队后走开」在异步轨不闭环，对应 Multica「成员完成→leader 重触发＋queued/dispatched 去重」；②任务级触发（触发即新建任务，而非固定指令续跑同一会话）；③触发器从「设置页的一张配置表」回到运行态视野（现状全局视图仅设置页 ScheduleList 一处，不带上次运行结果与下次触发时间）。webhook 维持 REQ-432 不做，Multica 的 delivery/幂等/过滤设计留作未来参照。
3. **注意力分级 inbox**：severity 三级＋订阅聚合——场景档 §3.2 L0/L1/L2 的产品面落点；没有它，「多团队并发」先崩的是人。现状（2026-12-03 核实）：挂起态（审批/追问/submit_review 共用会话级单槽 `interrupt_state`）与 `pause_state` **已在会话列表载荷中，但只在进入会话后渲染**（ChatWindow），侧栏零标识；挂起触达（REQ-395 系统通知）只挂在当前打开会话的流上——用户在别的会话时，另一会话的挂起既无提醒也无标记；委派列表接口仍按会话取（`GET /api/conversations/{id}/delegates`），运行中态在进程内存。跨会话聚合面以前端为主，需补一个小聚合接口。
4. **leader 简报的规范形态**：把「协调者系统协议（职责有序列表＋停止条件＋评估记录）＋roster（精确提及语法）＋自定义指令」三段式作为**组装函数**提炼——REQ-632 基础提示词的自然延伸；mention 语法与解析正则强对齐、协议文本单点化两条纪律直接随行。
5. **交接护栏**：direct-handoff 类协作模式（成员接力不经协调者）＋回环护栏数字（N 轮/M 次/失败/无主即回收协调者）——当前 transfer/mention 轨缺「接力失控」护栏，这是 Multi-agent 协作从演示走向常驻的门槛。
6. **技能交付回执**：本次 run 实际装配的技能清单＋verified 三态——小改动，可观测性收益大。

### 5.3 借鉴红线（明确不照抄）

- **默认无沙箱＋自动应答审批**（§3.5）：产品定位相反，不采纳；
- **多机 daemon 网络面**：单机自部署无此需求；但「编排器/执行器分离」在单机内已由外部 CLI 后端路径（runExternal）实现，无需 daemon 化；
- **PostgreSQL/Next.js/Electron 栈与 SaaS 化面**（seat/entitlement/billing 表族）：不迁栈。

## 6. 可插拔问题作答

> 开发者原问：团队管理、任务发布领取、开发流程这些相对独立的模块，是否应以可插拔可定制（选择）的形式提供服务？

**结论：借鉴 Multica 的「分包不分装」——逻辑上独立成模块，交付上一个内核；可插拔用在异构面（执行器/触发器/成员来源），定制点做在配置层（协作模式/流程状态），协作语义内核不做可替换服务。**三层形态：

| 层 | 内容 | 形态 | 本平台现状 |
| --- | --- | --- | --- |
| **内核固定** | 任务状态机＋run 队列＋事件账本＋注意力分级 | 单一语义全平台共享，不可插拔 | 缺任务实体与队列（§5.2 第 1~3 项补齐对象） |
| **配置点定制** | 协作模式（leader 路由/直接接力/mention 分散）、自定义状态与流程步骤、注意力分级规则、并发预算 | 产品层「选择」发生在这里——同一内核的不同参数化 | CollabMode×WorkflowMode 六轨道已是此形态（01 档 §二）；沿既有面扩展即可 |
| **扩展点插拔** | 执行后端（各家 CLI/ACP）、触发器（cron/wakeup/事件）、成员来源（内部/A2A/CLI/Embassy） | 接口化注册表，异构性大、值得插拔 | inference Registry（REQ-635 通用 ACP）＋连接器七类已是此形态 |

**理由**：①协作语义内核若可插拔，护栏/状态机/审计语义碎片化——Multica 内部**同一段协议文案四处拷贝即已漂移出事故**（MUL-6622），模块级漂移代价更高；②Multica 自己的源码结构（62 个 internal 包边界清晰）正是「模块独立演进、内核单一集成」，其市场成功（58.8k star）验证了「固定内核＋广适配」被接受；③本平台已有同构先例——可插拔面（inference/连接器）与配置面（CollabMode×WorkflowMode）都在，**真正缺的不是把已有模块拆成可替换服务，而是补上内核层缺失的任务实体、队列与触发器面**。

**落地候选路径**（供立项参考，须逐项复核后领号）：工作区任务板 MVP（任务实体＋看板视图＋指派复用既有成员/@mention 语义）→ wakeup＋cron 触发器 → 注意力 inbox 分级。与[场景设计档 §6](多agent协作场景设计.md) 实施顺序建议（工具面→质量面→规模面→人效面）对齐：任务实体是其中「规模面」与「人效面」的共同前置。

> **落地展开（2026-12-03）**：开发者定方向——工作区与项目解耦、项目保留会话形式、工作区改造为以任务为单位的工作方式，v1.2 新模块命名「工程/Engineering」；立项准备底稿=[124 号方案档](../../../research/03_工作方式类/02_工程/124_工程任务工作台方案_20261203.md)（八件候选 T1~T8 详设，未领号）。排序口径随之变化：本档 §5.2 按「机制缺口」排、任务实体列首位；可用性分析轮（2026-12-03 会话）按「痛点」把它排到末位；开发者按「产品形态」定向后，任务实体重新成为地基，「协调者自动回喂」由触发驱动升格为团队任务前置件。

## 7. 与既有档的关系

- [Janus任务总线调研](Janus任务总线调研.md)：姊妹档——Janus（企业 Agent 网络任务中间件）与本档构成协作栈两极（传输可靠性 vs 协作组织），范式对照与其 §5「本项目赋能分析：形态学 Multica＋协议语义学 Janus」的分工见该档 §3/§5；
- [多智能体Hub架构分析](多智能体Hub架构分析.md)：控制面/数据面分离红线、Market 可选性——Multica 是两条结论的**产品级实证**（其任务发布领取是「指派 push＋leader 路由」而非无主抢单市场，backlog 为停车场；Hub 分析 §1.2「Market 可选、小团队委派更高效」被其产品形态印证）；
- [多agent协作场景设计](多agent协作场景设计.md)：§5.2 缺口清单逐项对应其 §6 依赖清单（Scheduler/注意力分级/流程沉淀），§3.2 leader 协议对应其 §2.1 星型→层级演进的第一阶段；
- [01 平台内部多Agent协作实现方案](01_平台内部多Agent协作实现方案.md)：§5.1 对照表引用其三轨现状；§5.2 第 4/5 项（leader 简报/交接护栏）为其 §八开放问题的补充输入；
- [02 外部Agent协作实现方案](02_外部Agent协作实现方案.md)：§3.3 执行面对照其 §五 CLI 后端与 ACP 路线；
- [03 Embassy架构设计方案](03_Embassy架构设计方案.md)：无直接耦合；Multica 无 A2A 面（其成员间协作走自有任务板协议而非 agent 间协议），反衬「平台内协作不需要 agent 间协议」口径（01 档 §一）。

---

## 附：参考来源

- 仓库：https://github.com/multica-ai/multica（浅克隆基底 4e34fa28，2026-12-02；源码证据：server/migrations/001_init.up.sql、084_squad.up.sql、internal/handler/squad_briefing.go、internal/dispatch/reason.go、internal/service/task_claim_decision.go、pkg/protocol/messages.go、pkg/agent/ 目录组织）
- VISION.md（含中文版）：愿景与方法论
- 文档站：https://www.multica.ai/docs （Core concepts / Squads / How Multica works / Daemon and runtimes / Issue states / Security model / Autopilots / Skills / Triggering agents，2026-12-02 实查）
- 本地克隆：`D:\workspace\tmp-research\multica`（供后续源码复核；一次性调研工作区，不入库）
