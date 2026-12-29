---
module: 智能体
topic: Context 域事实源（总体实现方案·组件机制·演进跟踪）
desc: 上下文层技术沉淀——messages 组装十步管线/预算三档公式/双层压缩/tool 轮次保全/召回链/提示词装配九段/context.stats 账单；总体方案＋代码地图＋REQ/M 映射＋开放问题；姊妹档 53 号 Harness/55 号 Loop/56 号 Graph
req: [REQ-201, REQ-210, REQ-219, REQ-311, REQ-393, REQ-396, REQ-456, REQ-516, REQ-531, REQ-551, REQ-631]
docs: ["02 §6 五层总纲", "51 号体检", "37 号范式"]
synced: 2026-12-28
---

# Context：设计、实现与演进（2026-10-01 沉淀，2026-12-28 总体方案补齐）

> **定位**：Context 层（历史还原/预算治理/压缩/剪枝/召回注入/提示词装配）的域事实源——读完 §一 即可掌握本产品 Context 层的整体实现方式，§二 为组件级细节。技术总纲历史形态见 `docs/02 §6 五层总纲`（2026-11-01 起冻结，现状叙述权威移交 handbook 00 导读＋53~56 五层域档）；需求以 docs/01 REQ-201 行为准。
> **层边界**：Context 决定「模型每轮真正看到什么」。**不归**：工具装配与防护（→[53 号 Harness](53_Harness_设计实现与演进.md)）、迭代上限与挂起恢复（→[55 号 Loop](55_Loop_设计实现与演进.md)）、协作编排（→[56 号 Graph](56_Graph_设计实现与演进.md)）。
> **文档地图**：37 号（三层理论，历史参照）、38 号 A 阶段（上下文补零路线，已全部交付）、51 号体检（A-8 上下文纵深残留→§四）、docs/20 S2.17（上下文工程冒烟行）、123 号 §4.5（REQ-631 详设）。

## 一、总体实现方案

### 1.1 定义与实现形态

Context = 「模型每轮真正看到什么」的一层。**实现形态＝三个支点的组合**（services/backend/）：

1. **确定性预装配管线**（`buildRunContext`，context.go＋runner.go）——历史侧全部确定性处理、不调模型（压缩除外）：时间归并还原 tool 轮次→预算治理→压缩→裁剪→System 快照回注。产物是一次运行内全部模型调用共享的 histMsgs。
2. **召回注入链**（recall.go recallChain——REQ-676-ff89 分域归位自 runner.go）——Provider 有序链逐源注入 System 消息（kb→companion→memory→外部注册源），注入落库续轮可见（REQ-516），注入后预算复检（REQ-531）。检索本身归知识库/伴生域（kb/companion 包），本层管准入与组装。
3. **双层压缩**——跨 run 层：`summarizeContext` 八段式摘要持久化 `conversation.context_state`（游标复用）；run 内层：eino summarization 中间件按 standard 公式阈值挂载。**两层独立**：REQ-396 低成本摘要连接仅作用于跨 run 层，run 内层恒用本模型（诚实边界）。

**基本性质**：每次运行全量重建 histMsgs（无增量缓存）；压缩/裁剪/注入全部事件化透出（context.stats＋run.warning，不静默）；记忆外置——模型记忆=DB（message/run_event/context_state/召回落库）而非进程内存。

### 1.2 messages 组装管线（一次运行的十步序）

```
① Assemble：系统提示词装配（§1.5，随装配产物 BuildResult）
② 用户消息落库（多轮记忆来源）
③ EffectiveContextMode：预算档解析（会话覆盖 > Agent 级 > 默认 standard）
④ buildRunContext：
   ListMessages＋ListToolEvents → mergeToolTurns 时间归并（tool 轮次保全，§2.1）
   → effectiveBudget 预算治理：应用已存摘要（context_state 游标切分）
   → 超预算：压缩（REQ-631 重合并）或纯裁剪（尾部保留＋首条 user 保留）
   → 尾部 todoContextNote System 回注（清单快照，§2.6）
⑤ run.started 携 context_mode {mode,source} 生效值
⑥ 压缩/裁剪警告 → run.warning（末条附 compression 结构化字段）
⑦ 召回链循环：逐 Provider 注入 → retrieval 事件 → persistRecallInjections 落库
⑧ 注入预算复检（REQ-531）：总 tokens 超预算→注入区尾部优先整组删＋run.warning
⑨ context.stats 上下文账单（§2.7）
⑩ 交付执行（TurnLoop/Runner）；run 内 summarization 中间件在模型调用期按阈值生效
```

对比窗格路径只走 `trimMessagesToBudget` 简化裁剪；Resume 从 checkpoint 续跑不经 ④（历史在快照内）。

### 1.3 预算与档位

| 档位 | 预算 | 语义 |
| --- | --- | --- |
| compact | 6000 tokens 固定 | 紧凑档 |
| standard | `min(0.8×W, W−maxOut−65536)` 下限 24000 | 随模型窗口公式（REQ-631）；W=窗口，maxOut 缺省 16384 |
| full | 0＝不限量 | 存量行为；仅 tool 轮次保全＋剪枝增强，不裁剪不压缩 |

优先级：会话覆盖（conv.context_mode_override）＞agent.context_mode＞默认 standard（硬编码，无全局设置项）。窗口 W 三来源（resolveContextWindowFor）：连接 `context_window_tokens` 声明（迁移 092）→模型名前缀预设（`claude-`→200000、`gemini`→1000000）→`defaultContextWindow=128000` 回落；生效值随 context.stats 三键透出（context_window/context_window_src/max_output_reserved）。

### 1.4 召回链（Provider 目录）

| Provider | 触发 | 要点 |
| --- | --- | --- |
| kb | conv.EnableKB＋KBID＋KB 非 nil | topK 降级链 conv.TopK→kb.TopK→`4`；minScore 默认 0=不过滤；**检索臂=向量为主＋FTS5 BM25 词法混合增强（RRF k=60）——词法臂是增强不是兜底，embedding 不可用时检索直接失败降级不注入**（无纯词法回退；wiki 库零 embedding 依赖是独立路径）；graphrag 无命中降级向量（degraded）、全空走社区摘要 |
| companion | agent.CompanionOntology 或会话覆盖 | 伴生图语义检索（browse/resolve 式），失败降级不阻断 |
| memory | 会话归属工程或项目转发 | AcceptedMemories 全量注入（REQ-551 工程记忆源） |
| 外部注册源 | RegisterRetrieverSource 按名稳定序追加链尾（REQ-456） | Retriever 接口适配器；`defaultRecallTopK=5` |

所有 Provider 失败一律降级不阻断＋retrieval 事件透出（kb 带 hits/mode/entities）。注入落库（REQ-516）：system 角色＋meta.recall_source；去重=最近 40 条内同内容不重复落库（REQ-631⑤）。

### 1.5 系统提示词装配（九段序）

`composeInstructionWithScope` 拼接序：用户指令（agent.instruction，经技能注入）→ **base_prompt＋AGENTS.md 置于用户指令前**（REQ-632）→ onchat/onto_ops 能力纪律段（REQ-360/366）→ 任务简报＋任务工作目录（REQ-637）→ 项目本地目录说明（REQ-101/102）→ 清单回注（REQ-668，buildRunContext 尾部 System 快照：续跑/本轮=全文，新用户轮=未收尾 ≤10 项标题裁 120，不落库）。`instructionSegments` 按九个固定段头切分标注 source（base_prompt/agentsmd/skills/project_dir/task_brief/task_workdir/ontology_guide/onchat/onto_ops；未命中退化单 "base" 段）——REQ-311 A2 装配透镜的数据源。harness 侧提示词纪律（版本/条件段）详 53 号 §1.10。

### 1.6 配置面与持久化

| 配置 | 位置 | 默认 |
| --- | --- | --- |
| context_mode | agent（迁移 026）／会话覆盖（迁移 063） | ''＝standard |
| compact_policy | agent（迁移 064） | ''＝本 agent 模型；off＝仅剪枝；＜连接 id＞＝指定低成本连接（REQ-396） |
| context_window_tokens | model_connection（迁移 092，NULL=未声明） | 预设表→128k 回落 |
| top_k / min_score | 会话／KB 级 | 4／0 |
| EnableKB＋KBID／CompanionOntologyID／EngineeringID | 会话 | 关 |

持久化：conversation.context_state（摘要＋游标 ThroughMessageID＋CompactedAt）、message（含召回注入 system 角色）、run_event（tool.call/result——历史还原的另一半）、run 内层摘要**无持久化**（中间件实例随 Assemble 新建，跨 run 不保留）。

### 1.7 设计原则

1. **确定性优先**——能算的不调模型：归并/裁剪/预算全确定性；唯一 LLM 环节是压缩摘要（且低于 1500 tokens 不值得摘要直接裁剪）。
2. **记忆外置**——模型记忆全在 DB，进程内存不承载跨轮状态；注入落库保证 steer 轮/续跑可见。
3. **不静默**——压缩、裁剪、注入截断全部 run.warning＋context.stats 结构化透出；「配了看不出」类问题以生效值透出收口（budget_mode_source/context_window_src 同口径）。
4. **双层压缩独立如实**——跨 run 持久化层可用低成本连接，run 内层恒本模型；不宣称跨层共享。
5. **预算治理分层兜底**——历史裁剪（注入前）→注入复检（注入后尾部优先）→run 内 summarization（模型调用期）→通用结果封顶（53 号 toolcap）；四道闸各管一段。

## 二、组件机制详解

### 2.1 历史：tool 轮次保全（mergeToolTurns，A1/REQ-210）

消息＋run_event 按 (CreatedAt,id) 时间归并：tool.call 入 pending、tool.result 按 tool_call_id 配对；assistant 消息持久化晚于调用时回填 ToolCalls 并紧跟 tool 消息；**悬空调用**（中断/崩溃残留）补合成文本「（结果未知：该运行中断…勿盲目重试。）」，孤儿块在首条 user 前直接丢弃；恢复链路由 eino patchtoolcalls 中间件补合成结果（文案对齐，REQ-454）。收尾不变量检查：completed 时比对调用/结果计数，不一致 run.warning（REQ-210）。

### 2.2 预算治理（effectiveBudget／trimMessagesToBudget）

buildRunContext 内：先应用已存摘要（按 ThroughMessageID 定位切分），仍超则走压缩或纯裁剪。裁剪策略：保尾部 `budget/2` tokens＋首条 user 恒保留（dropped[0] 为 user 时），返回中文描述随 run.warning 透出。`StandardBudgetTokens` 同源供 run 内中间件阈值（summarizeTriggerTokens：standard 档同公式、compact/full 恒 0=不挂）。

### 2.3 压缩（双层）

- **跨 run 层**：触发=被裁段 ≥`compactionMinTokens`(1500) 且摘要模型可用；八段式固定结构（Primary Request/Key Technical Concepts/Files and Code/Errors and Fixes/Pending Jobs/Current Work/Next Step/Critical Context；无内容写「无」；保留精确路径/命令/错误串/数值，记录失败尝试，不提及压缩行为本身）；持久化 context_state＋游标推进；REQ-631 重合并=已有摘要再超预算时旧摘要以 user 角色「请合并更新而非照抄」并入摘要输入（旧「不再叠加压缩」口径已废弃）。
- **run 内层**：eino summarization 中间件（Model=本模型），ContextTokens 阈值触发；挂载失败诚实降级不阻断。

### 2.4 剪枝与封顶

`pruneToolResult`（模型输入侧）：>4000 字符保头 2400＋尾 800＋截断标注，作用于历史重建侧 tool 消息与摘要输入。存储侧 run_event 32KB 截断与进模型前通用封顶（12500 tokens spill 授权根）归 53 号（toolcap/tool.result 事件契约）——四道闸互补：源头分页（REQ-629）→toolcap 兜 MCP 不守约→prune 历史侧→32KB 事件侧。

### 2.5 召回链机制

Provider 签名统一（recallChain：输入 histMsgs 输出追加注入）；逐源统计注入量进 context.stats.injections；失败降级链见 §1.4。steer 轮全量重建历史时召回上下文靠已落库注入可见（不重跑检索——55 号 §2.2 边界）。

### 2.6 提示词装配与清单回注

九段序与透镜见 §1.5；AGENTS.md 链 `agentsMDMaxBytes=65536` 预算截断标注；清单回注（todonote.go）不落库、Resume 不经此路；条件纪律段按装配面 ToolNames 注入（53 号 §1.10）。

### 2.7 可观测（context.stats 账单）

字段全集：budget_mode（人话标签）／budget_mode_source／budget_tokens／context_window／context_window_src（declared|preset|fallback）／max_output_reserved／history_messages／history_chars／history_tokens／pruned_count／summarized／injections[]（source,messages,chars,trimmed,trimmed_messages）／injection_ratio／trim_ratio。压缩警告附 compression 结构化字段（kind/before_tokens/after_tokens/dropped/compactor——compactor 透出压缩执行方）。已知口径瑕疵：injections.chars 实为 rune 字符数，与 token 预算相除得 injection_ratio——单位错配（§五.2）。

## 三、实现现状（已交付能力表）

| 能力 | REQ | 里程碑 | 状态 | 验证 |
| --- | --- | --- | --- | --- |
| tool 轮次保全/预算三档/压缩/剪枝/召回链（A1~A5 主件） | REQ-201 | M37 | ✅ | 真机回归 11/11（compact 触发压缩持久化、轨迹回忆原话可证） |
| 悬空调用「结果未知」合成＋收尾不变量检查 | REQ-210 | M37 同轮 | ✅ | model.step 逐条可见 |
| Context 页签（五层视角） | REQ-219 | M50 | ✅ | headless 16/16 |
| 提示词装配透镜（instructionSegments 九段切分＋debug≥1 恒含 instruction＋装配卡分段视图） | REQ-311 A2 | M115 | ✅ | API 分段 chars 断言+UI smoke/req311/ |
| 上下文账单（context.stats 结构化全字段＋压缩 warning 带 compression） | REQ-311 A6 | M115 | ✅ | API 字段断言+账单卡 smoke/req311/ |
| 会话级 context_mode 覆盖（生效值随 run.started 透出） | REQ-393 | M189 | ✅ | 生效合并单测 |
| 压缩策略可选（compact_policy：低成本连接指定/off 仅剪枝＋compactor 透出） | REQ-396 | M192 | ✅ | 策略解析单测 |
| Retriever 接口化（外部检索源注册 recallChain 链尾） | REQ-456 | M252 | ✅ | 适配器单测 |
| 召回注入落库（system 角色＋recall_source meta；steer 轮重建可见） | REQ-516 | M323 | ✅ | 落库回归 |
| 注入预算复检（超预算尾部优先整组删＋诚实告警） | REQ-531 | M338 | ✅ | 复检单测 |
| 工程记忆源（memory Provider：AcceptedMemories 注入） | REQ-551 | M358 | ✅ | 注入回归 |
| 注入源中文标签（消英文裸词） | REQ-576 | M391 | ✅ | UI 标签断言 |
| 上下文工程：预算随模型窗口＋摘要重合并＋run 内压缩中间件＋注入去累积（迁移 092；standard 公式 min(0.8W, W−out−64k) 下限 24000＋窗口三源；移除 !stateApplied 守卫＝旧摘要并入重合并；去重=尾部 40 条） | REQ-631-2cea | M439-2cea | ✅（2026-12-01） | chat 单测 5 组（公式/窗口三源/重合并/封顶/去重） |
| 基础提示词＋AGENTS.md 链／执行纪律 v2·v3／任务简报／能力纪律段／清单回注（提示词侧交付账在 53 号 §三对应行） | REQ-632/665/668/637/360/366 | M440~M478 | ✅ | 详见 53 号同行 |

## 四、体检结论归档（39 号 A-8 → 指针）

> 39 号 A-8「上下文纵深无 per-section 归因」现役于 §五.1（39 号 2026-10-01 清理，结论归档 00 号）；38 号 A 阶段五件全部交付，路线档不再更新。

## 五、开放问题与诚实边界

1. **无 per-section token 归因**——预算消耗只有总账无分节账；且 injections.chars 实为 rune 字符数、injection_ratio 以字符数与 token 预算相除——**单位错配**（比率趋势可用、绝对值不可信）。调优靠 debug 装配快照间接观察。
2. **双 token 估算口径并存**——EstimateTokens（(ascii+cjk×2)/4）与 toolcap 的 charTokenWeight（ascii=1/cjk=2）不等价（对 ASCII 文本后者严约 4 倍）；两口径未单源。
3. **外部 CLI 后端旁路**——inference_backend 为外部 CLI 时由其自身 historyLimit 治理，context_mode/压缩/召回不生效（与 53 号 §1.3 执行世界表同源）。
4. **全局默认档无设置项**——standard 硬编码（context.go:148），无全局默认配置行；改默认需改代码。
5. **run 内压缩挂载失败静默**——中间件创建错误被 `_ =` 丢弃无日志（挂载失败=该 run 无 run 内压缩，仅诚实降级不留痕）。
6. **已落库召回注入不回收**——注入预算复检截断仅作用本轮装配内存态，已落库 system 消息续轮仍可见（续轮可见性优先的取舍）。
7. **召回链深度**——伴生检索 LIMIT/向量缓存冷启动等检索纵深归伴生线（40 号 A-3）；多库集合扩 Provider 挂需求池（19 号 KB 多库集合）。

## 六、维护约定

- 本档为 Context 域**新增演进的默认落点**：新 REQ 立项/交付后更新 §三能力表与 §五边界；**行为/机制变更同轮更新 §一 对应视图与 §二 组件小节**（纪律 7——现状叙述权威已自 docs/02 冻结区移交本档，只改这里）。
- 里程碑状态以 docs/02 §12 为权威，§三表只做域内速览；交付详录唯一家=需求档批节＋docs/20 验证行。
- 理论补充（上下文工程范式）沉淀 37/38 号体系，不在本档重复。
