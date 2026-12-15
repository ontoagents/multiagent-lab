---
module: 智能体
topic: Harness 域事实源（设计总纲·实现现状·演进跟踪）
desc: harness 技术沉淀单一事实点——层职责与代码地图、已交付能力表（REQ/M58 里程碑映射）、演进跟踪（触发驱动项）、开放问题与诚实边界；域内文档导航
req: [REQ-14, REQ-190, REQ-191, REQ-201, REQ-202, REQ-203, REQ-204, REQ-206, REQ-214, REQ-219, REQ-224, REQ-231, REQ-232, REQ-225, REQ-317, REQ-322, REQ-323, REQ-330, REQ-354, REQ-355, REQ-356, REQ-360, REQ-362, REQ-561]
docs: ["02 §6 五层总纲", "38 号 B 阶段", "51 号体检", "17 §4.3"]
decisions: [D-O13]
synced: 2026-12-15
---

# Harness：设计、实现与演进（2026-10-01 沉淀）

> **定位**：harness 域（工具装配/防护 hooks/审批 gating/验证背压/重试/沙箱运行后端/事件契约）的**单一沉淀与演进跟踪点**——把散在 38/51/02/17/31/41 各档的 harness 内容收敛为一处导航与一张现状表。技术总纲以 `docs/02 §6 五层总纲` 为准（本档引用不重复）；需求行以 `docs/01 §3.9` / `docs/18` 为准；本文维护「实现到哪了、下一步什么在等触发」。
> **文档地图**（harness 相关内容分布在哪）：
> | 档 | harness 相关职责 |
> | --- | --- |
> | [38 号](docs/research/02_智能体/38_智能体演进路线建议_HarnessLoopGraph.md) | 分层理论与 B 阶段执行面补齐（**历史路线档**，B1~B5 已全部交付，不再更新） |
> | 51 号体检（2026-10-01，已清理） | harness 专项体检——结论归档于本档 §二.5，W 系列全部归并落地 |
> | docs/02 §6 五层总纲 | 技术方案事实源（层定义+代码承载对照；「配置聚合呈现≠层职责混淆」） |
> | docs/01 §3.9 + docs/18 | 需求行：REQ-202/206/214/219/224/231/232/225 |
> | [17 号 §4.3](../01_整体设计/17_产品_信息架构与界面设计.md) | 侧板 Harness 页签 IA 定案（五层视角并列、审批开关迁侧板落点） |
> | [31 号](docs/research/02_智能体/31_智能体对接DeepSeek-Harness_可行性及方案分析.md) / [41 号](docs/research/02_智能体/08_调研预研/外部平台调研/41_DeepSeek-Harness_实现方案深度调研.md) | 外部 harness（dsh）对接方案与源码级参照 |
> | docs/20 | 冒烟检查行：S2.18（执行面）/2.24（分层侧板）/2.26（审批面） |
> | [54 号 Context](54_Context_设计实现与演进.md) / [55 号 Loop](55_Loop_设计实现与演进.md) / [56 号 Graph](56_Graph_设计实现与演进.md) | **姊妹域档**（2026-10-01 同构沉淀）——五层各域事实源并列，五层总纲的域内展开 |

## 一、设计总纲：harness 层是什么

harness = 模型之外「怎么把事做安全、做扎实」的一层。五层视角（Model/Context/Harness/Loop/Graph）中，**归 harness**：工具面（装配/来源/前缀）、防护（hooks/SSRF/安全根）、审批 gating、验证背压、重试、沙箱执行后端；**不归**：Context（预算/压缩/剪枝/召回）、Loop（迭代上限/checkpoint/续跑）、Model（连接/采样/推理后端选择）。侧板配置页签跨层聚合呈现，层职责以本口径为准。

**组件与代码地图**（backend/）：

| 组件 | 代码 | 职责 |
| --- | --- | --- |
| 检索源接口族 | `internal/chat/{runner.go,kbsource.go}` | 对话召回三源接口反转（nil=未接入降级）：CompanionSource〔REQ-170〕/CommunitySource〔KB-5③〕/KBSource+KBAdminSource〔REQ-355 R1——chat 零 kb import，api.NewKBChatSource 适配 kb.Service；recallKB 经 RetrieveContext 单方法检索+渲染〕 |
| 装配链 assembleTools | `internal/chat/assembler.go` | 8 步管线：内置勾选→技能白名单→连接器（mcp 直通/k8s·ssh 经插件服务 :8093）→本体 facade→项目文件→执行面原语→hook 包装→审批包装；`{连接器实例名}__{tool}` 前缀改名；先到先得+重名告警 |
| HookChain | `internal/tool/hooks.go` | PreHook（带 guard 名，拒绝=结构化回执回喂+hook.denied 审计事件）/PostHook；fetchGuard（http_fetch 内网预检，启用）/cmdGuard（run_command 危险命令守卫，启用）；双接口工具保留 Invokable/Streamable 路径；PostHook 当前仅观察 Invokable 成功结果 |
| 审批 gating | `internal/tool/approval.go` | 三档 off/danger/all（danger 含 run_command、内置写类与出网工具、连接器/MCP 非只读工具；ontology 写类例外入审）；审批经 Invokable 路径执行，不支持审批或元信息不可用时装配报错；挂起经 checkpoint（SuspendedAt 持久化），恢复先检查超时再消费决议；approval_exempt 仅作用于首次调用 |
| 验证背压 | `internal/chat/verify.go` | verify_on_stop：运行收尾执行验证命令，失败→run.finished reason=verify_failed+独立 verify.failed 事件 |
| 重试 | `internal/chat/retry.go` | 幂等错误白名单 N=2 指数退避（当前仅装配期 MCP 拉取） |
| 沙箱后端 | `internal/runtime/` | inprocess/docker/k8s/auto（lastGood 粘滞）+agent/run 两作用域；runtime_settings DB 覆盖 env（REQ-191）；启动对账/确定性路由/端口探测/回环绑定（REQ-236） |
| 事件契约 | `internal/chat/runner.go`（渲染层归并与时序条在 `web/src/components/TraceDrawer.tsx`——REQ-284：连续 delta 归并思考/正文段+四泳道 waterfall，治逐 token 行） | run_event 全集（tool.call/result 32KB 头尾截断/verify 独立事件/connector.degraded/hook.denied/approval.granted·denied 带 decision_source/run.started 生效策略透出 tool_approval {mode,source}） |
| 装配预览 | `internal/api/handlers_toolpreview.go` | GET /api/agents/{id}/tool-preview（四源合并确定性预览+遮蔽告警，零 MCP 拨号）+ GET /api/hooks |
| 分层侧板 | `web/src/components/AgentSidePanel.tsx` | Harness 页签：运行后端/沙箱资源/工作目录/验证命令/审批策略（三档+豁免+超时）/工具预览卡/hooks 卡（后端读取） |
| 外部 harness 接口 | `internal/inference/acp.go` | dsh 通道面（ACP 长驻 stdio/session 语义转译/权限默认 deny；外部 CLI 后端不走装配链——harness 配置对其不生效） |
| 外部 harness 接口（SDK 审计） | `internal/inference/sdk.go` | dsh `--profile sdk` 事件审计通道（REQ-206/M41 S3：session.event 全量转译 external.audit 落 run_event——治理面 sandbox/approval+请求面 request/header/context 仅此通道可见；无生命周期面〔resume/取消/权限/MCP 归 acp.go ACP 主通道〕；一次 Run=一进程一会话一轮，turn/end 或 idle 结算+静默收尾+shutdown） |

## 二、实现现状（已交付能力表）

| 能力 | REQ | 里程碑 | 状态 | 验证 |
| --- | --- | --- | --- | --- |
| 上下文工程（相邻层前置） | REQ-201 | M37 | ✅ | 真机 11/11 |
| 执行面原语+hooks 骨架+verify 背压+重试 | REQ-202/203 | M38 | ✅ | 真机 12 断言 |
| Loop 持久化 checkpoint/续跑/usage | REQ-204 | M39 | ✅（核心） | 真机 9/9 |
| 连接器统一抽象+插件服务+凭据加密 | REQ-214 | M46 | ✅ | 真机 GLM run |
| 分层侧板 Harness/Context/Loop/Graph 页签 | REQ-219 | M50 | ✅ | headless 16/16 |
| dsh 通道面 S1+S2（外部 harness） | REQ-206 | M41 | ✅（S3 可选待领取） | stub ACP 单测 |
| 事件契约（审计事件/截断/独立 verify） | REQ-224 | M52 | ✅ | 单测+真机 |
| 审批三档+豁免+挂起超时+生效透出+装配预览 | REQ-231 | M58 | ✅ | danger 命令无审批前副作用；过期批准自动拒绝；新增豁免保留旧挂起决议与审计 |
| 沙箱纵深（work_dir volume/run_command；出网策略评估不做） | REQ-225 | M53 | ✅ | 执行世界/目录/审批三前置；danger 与 all 档逐调用审批 |
| hooks 可配置化（agent 级开关/自定义 deny 规则） | REQ-232 | M59 | ✅（2026-10-13 M59 领取交付：迁移 046 hooks_json+BuildHookChain agent 级装配+GET /api/hooks 生效链+hooks 卡可配化；run_command 消费绑定 REQ-225② 同轮兑现） | 单测+headless 7/7 smoke/req225/ |
| 审计族 live 透出（审批决议/守卫拦截/验证背压/连接器降级/产物/CLI 运行中进聊天流） | REQ-311 A1 | M115 | ✅ | 真机 connector.degraded live 卡实锤（坏 MCP 即时拒）+UI 16/16 smoke/req311/ |
| 对话执行过程树形化（tool_call_id 栈式调用树〔委派嵌套为子节点〕/live 展开·完成自动收起摘要行/入参单行滚动/分级按钮上浮对话框上方） | REQ-317 | M119 | ✅ | 真机 GLM 三调用链+UI 14/14 smoke/req317/ |
| 对话窗口交互重排（过程显示三档迁头部 ops 行紧邻观测——对话历史上方「看什么」控制归一处/REQ-302 会话伴生选择器迁输入区 chips 行伴生 chip〔头部零本体选择控件〕/移除最大迭代静态标签与 composer 工具条；顺修伴生切换裸 PUT 盲清 title 存量缺陷→patchConv 合并式） | REQ-322 | M124 | ✅ | UI 22/22 smoke/req322/ |
| 对话过程可观测三整理（「过程」单入口面板=显示档+采集档+关系说明〔答「是否重复」〕/伴生沉淀卡归组〔处理中展开、完成自动收起、手动优先〕/执行树叶级收放〔活跃叶子自动展开执行细节、完成自动收起〕；顺修 live 判定工具执行窗口整树反收+委派归组劈组〔subagent 事件劈 tool.call/result 两组〕→整轮一棵树） | REQ-323 | M125 | ✅ | 真机 GLM 项目委派链+UI 21/21 smoke/req323/ |
| 伴生沉淀过程呈现解耦（伴生管线过程事件出聊天流进右上角悬浮胶囊 CompanionCapsule〔与 chat-stop 对角对称；started 出现→增量摘要→终态定格淡出可点回→明细面板〕/companion.hit 保留流内〔本职 vs 旁路分界〕/REQ-323 伴生组退役留回放摘要行/live「运行完成」卡改插助手消息之后对齐回放；**前置件=收尾轮询游标修复**——order=desc 最新窗+sawDone 基线闸，治 limit:50+ASC 恒取最老 50 条的盲区〔60 存量+2 新鲜 API 实锤，修复前实测 197 条会话「对话完等很久不显示、切回来才显示」〕） | REQ-330 | M129 | ✅ | 真机 GLM 伴生链+UI 17/17 smoke/req330/ |
| 对话界面配置归位与会话文件附加（TraceDrawer 去设置化〔显示/治理区退役→过程面板+⋮会话设置；原始 JSON/时序条改轨迹局部开关〕/头部⋮会话设置面板=会话级配置单一入口〔重命名/审批/检索参数/伴生/智能体配置〕方块侧板钮退役/发送框收敛〔模型 chip 退役模型归智能体、伴生迁⋮、/ 触发快速配置、回形针附件上传入工作目录随消息发送〕/智能体默认工作目录〈DB 同级 agent-files/{id}，客户端数据目录内〉） | REQ-336 | M136 | ✅ | UI 20/20 smoke/req336/ |
| 对话式本体构建工具组（ontochat_start/turn/save/export_ttl 四件——包装构建平面 /api/ontochat/* REST：guided/quick 双模式+202 job 工具内轮询同 ONTOCHAT_LLM_TIMEOUT·超时 job_id 续查+save confirm_note 确认纪律与门禁明细透传+export_ttl 草稿 TTL 直出〔24KB 截断+计数+已入库回填指引，导出≠入库〕；Registry 注册**不进任何默认 agent 工具集**、Agent.Tools 显式勾选生效；ontochat_save 入 REQ-231① 危险清单 danger 档同审=审批双保险，其余三件只读/过程类免 danger 档；BUILD_SVC_URL 直连双进程可用+不可达诚实回执；引导段模板落 handbook/04_本体/02_构建.md（原 platform-knowledge，REQ-570 迁移）） | REQ-354 | M154/M160 | ✅（2026-10-17 领取交付：真机 GLM 全链〔quick 访谈→CQ 列号确认→58.7s 草稿 98.95→save 201+quality-history 双行〕+审批链真机〔all 档 run.interrupted 挂起→resume approve 执行〕+headless 8/8 smoke/req354/；**P2 2026-10-18**：跨动线深链〔ToolLine 深链钮→OntoChat 流程页焦点续作/资产详情〕+审计两列〔tool.WithCaller 上下文→构建平面 source/agent_id〕+export_ttl 工具，真机 GLM 15/15 smoke/req354-p2/） | 单测 7+4 组+22+14 包绿+真机×2+8/8+15/15 |
| 对话时间线按序交错与执行详情完成收起（ZCode 式对话流：applyRunEvent 正文按模型步分段〔closeTailSegment 过程事件到达关段/空段弹出防幽灵气泡，思考卡按步拆分 evKey 步序号〕+RunBlock 整轮归组〔run.started…终态 done 收起一行任务小结〔工具数/委派/思考字数/耗时/tokens，自 __tool_phase 组 calls 统计〕+最终回答外显块下+重展回看；异常态 stopped/interrupted/error/verify_failed 平铺不收起；纯问答轮不包块〕+toBubbleList 共用管线主区/对比窗格/块体三面同构） | REQ-362 | M162 | ✅ | 真机 GLM+UI 23/23 smoke/req362/（分段 chat-md≥2 实锤/收起摘要/回放同构/显示档联动/审批挂起链） |
| MCP 工具清单装配缓存（FetchMCPToolsWithHeaders 进程内缓存：key=serverName+URL+认证头 FNV-1a 指纹〔凭据变更即失效〕/TTL 60s MCPTOOLS_TTL 可调/失败不缓存降级语义沿旧/上限 64；ontology facade 与 Agent 级连接器同一装载函数双双受益；诚实边界=listChanged 长连接订阅不做 TTL 收敛） | REQ-356 | M156 | ✅（2026-10-21 清账批：stub MCP server 单测 3 组=TTL 内零握手/过期重拉/换头失效+失败不缓存） | 单测 3 组+18 包绿 |
| 伴生图语义检索工具+自动入图基准门控（companion_search 内置工具〔browse/resolve 式：NL→语义匹配→实体+邻域；默认关 92 号 §5.2，Caller 缺省解析伴生绑定；tool→companion 环经装配闭包破 REQ-355 R2〕+Service.AutoIngestGate 钩子〔nil=零变化，主链路 diff=一个 nil 分支〕+evaldata RecallFloorGate 冻结验证集地板门控〔τ∈[0.60,0.80] 默认 0.60，COMPANION_BENCHMARK_GATE 显式开启；任意域无信号诚实放行〕+迁移 051 reject_reason 归因；EvoOntology 借鉴 D-O26 署名 93 号 §7.4） | REQ-358 | M158 | ✅（2026-10-21 清账批：A 基准跑落词法 0.033/向量 0.967/向量+2跳 1.000〔31 号三轮挂账清账〕+真机 delta 5 干扰候选注入 0.600→0.300 判负向） | 门控 stub 单测 4 断言+store 归因+18 包绿+真机 eval |
| 对话建本体能力产品化（**能力开关**：Agent.OnchatMode 字段+侧板分区〔开关/默认模式/产出清单〕+装配自动并入四工具与手勾并集+**内置纪律段注入**〔instruction segment source=onchat 沿本体指引段先例，防误触发纪律内置〕——引导段手工粘贴退役；**页面渠道流程**：OntoChat 新建入口「在智能体对话中构建」显式选项〔channel-first 会话由智能体 start 保审计归因+预填不代发〕+中途携 session_id 转对话+渠道列表兜底〔已具能力置顶/平台助手/一键新建本体工程师预设〕；**平台助手默认挂载四件**〔92 号 §5.2 原则②默认关修订：显式引导面〕+**本体工程师预设智能体**〔演进位=内置本体专业能力触发驱动〕；产出清单=构建平面 List 增 agent_id 过滤；会话级工具注入不做〔方案 2/4 独立形态退役，与 REQ-336 收敛相逆〕） | REQ-360 | M161 | ✅（2026-10-21「拉取最新代码，领取需求开发」批：迁移 050 onchat_mode+装配自动并入四工具〔onchat 来源标注，与手勾并集〕+内置纪律段注入〔REQ-311 透镜 source=onchat〕；页面渠道 AgentChannelModal build/handoff 双模式+eino.chat.preset 预填不代发；平台助手内置行迁移默认 guided〔白名单放行可关〕+本体工程师预设一键新建；ListByAgent agent_id 过滤+侧板产出清单+继续深链；顺修 buildPath 一次性迁移吃深链〔ToolLine 深链同病〕；headless 29/29 smoke/req360/+真机 GLM 5/5 live〔ontochat_start 装配并入+审计归因 agent_chat+一次一问纪律实锤〕） | 单测 7 组+17+17 包绿+headless 29/29+真机 5/5 |
| 平台助手管理面 CLI 化（manifest 驱动 ontoapi 单二进制+platform_cli 工具接线——ro 直行/rw danger 审批/deny 默认拒绝沿 REQ-186 口径；免沙箱直 exec 可信二进制；对话执行任何页面管理面操作；REQ-360 对话建本体四工具的泛化形态） | REQ-561 | M368 | ✅（2026-11-01 交付：ontoapi 单二进制 manifest 26 端点三档分级〔ro 直行/rw danger 审批/deny 拒绝〕+platform_cli 直 exec 免沙箱+EnsureAssistantTools 基座 11 工具） | chat/api 单测+真机 |
| 外部 harness 治理面（页签诚实降维+dsh 权限转审批） | REQ-206 余项 | M41 真机联调轮 | 📋 归 REQ-206 扩注 | — |
| 工具失败容错回喂（执行失败不炸 run——错误转结构化 JSON tool result 回喂〔hint 含截断调参指引〕+run.warning 留痕；中断类〔审批/ask_human〕与 context.Canceled 原样透传保挂起/停止语义；流式工具保 StreamableTool 断言、调用期与流中途错误同口径；沿 REQ-319 A1 委派降级先例推广到全部工具；TodoCard 超长清单限高+折叠同轮） | 报障迭代 2026-10-20 | — | ✅ | chat 单测 6 组+UI headless 10/10 smoke/toolerr-iter/ |
| 工具事件契约规范单点（chat/toolevents.go NormalizeExternalToolEvent 挂 external.go adaptEmit——外部三适配器 name/args 历史键归一为进程内同形 tool_name/arguments〔不留旧键别名〕+三适配器 tool_call_id 透传；外部后端工具调用自此计入轨迹面板配对与 agenteval 轨迹断言——T1「零工具调用」测量假象根治面之一） | REQ-627-2881① | M435-2881 | ✅（2026-12-01 A/B/C 批首件；规范化 8 例单测） | chat/inference/agenteval 三包绿 |
| agenteval 多步任务集+度量护栏（7 题夹具集〔testdata/multistep/，Setup 幂等装配 ms-\<id\>/ 子目录+Validate 确定性文件校验〕+Task.MinToolCalls≥3 硬断言〔min_tools 判定〕+FileCheck 一票否决〔确定性校验优先于 Judge〕+AGENTEVAL_SET=seed\|multistep\|all/AGENTEVAL_WORKDIR/Judge 超时 120s 默认〔治 judge 挂死 600s〕+t1-ab.sh 泛化 B 臂可选；补齐前真机基线待凭证窗口——20 号 4.298） | REQ-627-2881②③ | M435-2881 | ✅（2026-12-01） | agenteval 单测 5 组+三包绿 |
| 未知工具名回执回喂（两处 ToolsNodeConfig 设 compose UnknownToolsHandler〔newChatModelAgent+plan_execute 执行器〕——幻觉工具名返回 {unknown_tool+available≤15+hint} 结构化回执回喂+run.warning 留痕，不再 NodeRunError 终止整 run；多步集 ms-unknown-tool-recovery 题=确定触发回执路径的回归位） | REQ-628-3f9a① | M436-3f9a | ✅（2026-12-01） | chat 单测 TestUnknownToolReceipt |
| 文件编辑与读取基础件（edit_file 字面精确编辑〔唯一匹配/多命中 line_hint 回执零写入/replace_all/写类 danger 档〕+read_file 行分页〔offset/limit ≤2000 行且 ≤50KB+续读提示，work_dir 与项目两形态〕+grep 250 命中跳 dist+glob 1000；实现取舍=自研薄原语非 Eino filesystem——审批/hooks 管线同构优先，123 号 §4.3④ 如实） | REQ-629-178f | M437-178f | ✅（2026-12-01） | tool 包单测 6 组 |
| 主机命令执行（显式开关）——run_command 进程内形态〔agent.host_exec 默认关+绑定目录+审批 danger/all 三前置；120s/600s；退出码数据化 [exit code: N]；保尾 64000+完整落盘 .ontoagents/jobs/；超时 124 转后台；shell 自适应 sh-c·cmd /C〕+job_output/job_status/job_kill 后台三工具〔进程内存态 lost 如实〕+装配双形态 switch〔沙箱世界零变化；主机形态非沙箱诚实 warning〕+进程组助手 tool 包复刻；**不是沙箱不宣称隔离**（开关+审批+cmdGuard 兜底） | REQ-630-041f | M438-041f | ✅（2026-12-01） | 迁移 091+tool 单测 5 组+chat 装配闸 |
| 平台基础提示词+AGENTS.md 链（基础提示词四段〔环境/工具纪律/输出纪律/平台资产入口；harness_prompt_version=v1〕前置 agent.use_base_prompt 默认开〔迁移 093 三态 *bool——缺省字段不得落关闭〕+AGENTS.md 根文件 SafeJoin 65536 预算截断标注〔不依赖开关〕+透镜 base_prompt/agentsmd 两段+前端 Switch；关闭=用户指令逐字回归存量单测断言；不做子目录动态发现） | REQ-632-98e1 | M440-98e1 | ✅（2026-12-01） | 迁移 093+chat 单测 4 组 |
| 基础提示词 v2·执行纪律层（REQ-632 演进件，2026-12-15 负责任务差距归因主因〔纪律层〕对症——工具纪律增文件工具路由行〔read_file+run_command 同挂载〕+执行纪律段恒注入〔多步任务计划先行〔todo_write 条件子句〕/查证不反问/持续推进不提前收工/完成自验〕+后台任务段〔job_output 挂载：记 job id/查询不重复执行/不忙等〕；条件段按装配面 sc.ToolNames 注入〔三条装配路径回填〕——平台助手等无工具 agent 只得无条件句；harness_prompt_version=v2；dsh 提示词纪律句式借鉴不引机制〔计划门/goal 续跑未做〕） | REQ-665-47f0 | M475-47f0 | ✅（2026-12-15） | chat 单测 6 组 |
| 文件删除原语 delete_file（授权根内 SafeJoin+符号链接双闸；recursive 参数；**装配闸=审批档 danger/all**——run_command 同口径，默认档不装配；危险清单逐调用审批、豁免清单可免审） | REQ-666 | M476-9ef5 | ✅ | tool 双闸用例＋chat 装配闸三态用例＋端到端审批卡批准后真删（20 号 4.337） |
| 智能体侧板「执行·Harness」分区卡重排（运行/文件安全根/执行开关/工具审批/防护与审计五卡＋开关行）＋执行面原语装配预览（按表单值推导装配状态）＋工具预览卡按来源分组＋危险计数 | REQ-666 | M476-9ef5 | ✅ | web build（tsc＋lint-tokens）＋实例走查截图（20 号 4.337） |
| 任务清单生命周期（todo_write：cancelled 终态＋`todos: []` 清空＋patch 保序；**按轮封存**——迁移 099 conversation.todo_run_id＋ctx 挂运行归属 tool.WithTodoRun，新用户轮不继承非本次运行写的清单，续跑语义沿用；交付卡兜底只读本轮清单） | REQ-668 | M478-79d0 | ✅ | tool 生命周期三组用例＋迁移 099＋chat 端到端封存/交付卡分轮（20 号 4.338） |
| 任务清单回注（buildRunContext 尾部 System 快照：续跑/本运行所写＝当前清单全文；新用户轮＝上一轮未收尾项≤10 项；已收尾不注）＋收尾纪律（基础提示词 v3：todo_write 子句补「完成即标 done／不做标 cancelled／结束前收尾」） | REQ-668 | M478-79d0 | ✅ | chat 回注用例＋v3 文案断言（20 号 4.338） |
| 任务运行装配面与运行生命周期钩子（任务绑定会话〔conversation.task_id 非空〕的系统提示词末尾追加「# 当前任务」简报段〔标题/目标/验收标准＋交付块协议〕与「# 任务工作目录」——透镜 task_brief/task_workdir 两段；任务目录在 resolveWorkRoot 首位优先〔verify_on_stop 验证目录与外部推理后端 Cwd 同取〕；chat.Service.RunObserver 钩子〔分发点 emitAndRecord：run.started／终态，未登记=零行为变化〕+TaskRunObserver 任务状态回执+启动对账；顺修外部推理后端 run.finished 载荷补 reason） | REQ-637-6740 | M445-6740 | ✅（2026-12-05 T2 交付——后端先行，任务板界面随 REQ-638；任务状态机与端点详录见 handbook 03_工作方式类/02_工程/01_工程） | chat 端到端单测（真实装配＋桩模型）+隔离实例真机冒烟 76/0 smoke/req637/ |
| 执行期超时统一入口+连接器周期探测 | 51 号 W6 | — | ⏳ 需求池观察条目 | — |

## 二.5 体检结论归档（51 号 → 指针）

> 51 号 Harness 体检 12 项结论（P-H1~6/A-H1~6）**已全部吸收**：✅ 项由 REQ-224/231/232 交付承载（M52~M59），余项现役于上方 §二（REQ-225/REQ-206 余项/W6 行）与 §三。逐项归并表原文见 git 历史（2026-11-01 整理轮指针化，纪律 8——现状区不留过程档案）。

## 三、开放问题与诚实边界

1. **MCP 读写分级依赖工具标注**——danger 档依据 readOnlyHint=true 免审；未知或 false 保守审批（REQ-392）。
2. **挂起超时仅在恢复重入时判定**——挂起中无后台时钟；SuspendedAt 随 checkpoint 持久化，过期的定向批准也拒绝，旧状态缺失/不可解析时间戳不追溯超时。
3. **纯流式工具的人工审批尚不支持**——all/danger 模式装配明确报错（包括列入豁免清单的纯流式工具）；双接口工具审批采用 Invokable 路径，完整流式审批协议后续独立演进。
4. ~~hooks 不可配置~~——**已交付**（REQ-232/M59 ✅ 2026-10-13：hooks 可配置化+agent 级开关+自定义 deny 规则；本条原为滞后残留，2026-10-24 顺修）。
5. **外部 CLI 后端旁路**——inference_backend 为外部 CLI 时 harness 配置全部不生效，侧板降维标注随 M41 真机联调轮（51 号 W5 定案：UI 标注+保存校验都做）。
6. **装配预览不含本体 facade 与会话形态工具**——onto_* 随对话挂载、todo_write 仅会话内，预览为能力面口径（诚实注记在端点响应）。

## 四、维护约定

- 本档为 harness 域**新增演进的默认落点**：新 REQ 立项/交付后更新「实现现状」表与「开放问题」；里程碑状态以 docs/02 §12 为权威，本表只做域内速览。
- 51 号体检已指针化（§二.5，原文 git 历史可查）；38 号保持历史档不动。
- 理论补充（五层模型、外部 harness 对比）继续沉淀 36/37/38 号体系，不在本档重复。
