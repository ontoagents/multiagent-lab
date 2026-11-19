---
module: 智能体
topic: Embassy 架构设计方案（多Agent 协作专题）
desc: MCP-only 能力收编为 A2A 成员的实现方案——mcp 连接器→a2a 连接器的"编译器＋运行时"（Cataloger/Runtime/Bridge/Registrar 四模块），含映射规则、里程碑路线、测试矩阵与仓库事实校订记录；Embassy 实施单源
synced: 2026-11-12
---

# Embassy 架构设计方案：MCP 能力收编为 A2A 成员

> [专题导读](README.md)第三档（方案档）。来源：Coze 调研原件（2026-11-12，AIGC 标识见附 C）经同日仓库代码逐条校订——**本文为 Embassy 落地实施单源**，校订清单见附 B。
>
> 配套阅读：[多智能体Hub架构分析](多智能体Hub架构分析.md)（命名决策 §4.3、价值分析 §6/§7）；[A2A_MCP协议研究](A2A_MCP协议研究.md)（协议版本事实）；[02 外部Agent协作实现方案](02_外部Agent协作实现方案.md)（现状地图＋§八研究方向索引）。
>
> **一句话定位**：Embassy 是"mcp 连接器 → a2a 连接器"的编译器＋运行时——把存量 MCP-only 能力翻译成标准 A2A 外部成员，使三轨编排（agent_as_tool / workflow / transfer）零改动地消费它们，作为"多 agent 协作复杂任务处理"的工具面扩张。
>
> **落地形态**：先作为平台组件（`backend/internal/embassy` 包）保持依赖收敛；保留抽独立仓库的演进路径（§14）。

---

## 1. 设计原则

| # | 原则 | 含义 |
|---|------|------|
| P1 | **纯翻译，不做 agent** | Embassy 只做协议翻译与执行代理，不内嵌 LLM 编排（多工具路由用声明式映射解决，§5-D5）；行为确定、可测、可审计 |
| P2 | **零侵入编排内核** | 产物是标准 a2a kind 连接器；chat/三轨侧不出现任何 `if embassy` 分支 |
| P3 | **复用自研 A2A 栈** | 状态机、card 治理、脱敏、审批口径全部继承 `internal/a2a` 与连接器既有实现；不引入 a2a-go 官方 SDK 造成双栈 |
| P4 | **依赖收敛** | embassy 包只依赖 a2a 协议类型与 MCP client 抽象接口；store/chat 经窄接口注入——为抽独立仓库留缝（§14）；**不新增第二套 MCP SDK**（校订，见 D4） |
| P5 | **能力如实标注** | 沿平台 A2A 口径：不支持的能力在 card 中显式声明 false，不做假模拟 |

## 2. 现状衔接：可复用的仓库资产（2026-11-12 实查校订）

| 资产 | 位置（实查） | Embassy 用法 |
|------|--------------|--------------|
| 自研 A2A 协议栈 | `backend/internal/a2a/`（a2a.go/client.go＋8 个测试文件；REQ-369 起建，REQ-441~446 深化） | 复用协议 wire 形态（task 状态、card 结构、错误码空间）与治理口径 |
| message/send 异步任务化 | `a2a.HandleRPC`（a2a.go:170；message/send :197、stream :313、tasks/get :527、tasks/cancel :562、card :102；路由挂载在 api/server.go REQ-369 起） | Embassy 端点沿用同一模式包装同步的 tools/call |
| input-required 生产＋Resume 往返 | REQ-443/M239（a2a.go `input_required` 语义＋-32004 审批闸门 :166） | P1 承接 MCP MRTR 多轮请求的对偶映射（§7.4） |
| card 脱敏 | `sanitizeExternalError`（a2a.go:448，REQ-444/M240——内部细节不外泄、概要截 200 字符，仅用于 failed 任务 ErrorText） | Embassy 对 MCP 错误外发前同口径脱敏 |
| 连接器多 kind 抽象 | `internal/store/connectors.go`：kind 白名单 mcp/a2a/cli/stdio/kubernetes/ssh（:19-24）；字段 tools_json/card_json/tested_at/status_detail | 输入=mcp kind 连接器；输出=自动注册的 a2a kind 连接器（card_json/tools_json 直接复用字段） |
| 连接器测试回写 | `testConnector` 真握手回写（api/handlers_connectors.go:465-488） | Embassy 收编动作纳入同一健康检查与回写链路 |
| 外部成员适配桥 | `chat/external_member_agent.go`（REQ-446/M242）＋`assembleExternalMemberAgents`（chat/assembler.go:894）＋`a2aMemberInvoke`（chat/a2a_member.go:89） | 产物注册后自动获得三轨委派能力，零改动 |
| 失败降级与过程可视化 | 降级回喂 REQ-319（a2a_member.go:118）；`external.audit` 跨协议过程转译 REQ-428 | 委派失败口径与任务时间线直接继承；P2 进度事件对接此面 |
| a2a_task 存储＋存量治理 | `internal/store/a2a_task.go`（migrations/062；重启对账标 failed＋30 天保留清理，server.go:201-205，REQ-445） | Embassy 端点的任务沿同表同治理 |
| SSE 流式 | `message/stream` 快照流＋RunStreamFunc delta（REQ-442） | P2 阶段 Embassy 进度事件对接（§11 M3） |
| 凭据治理 | AES-256-GCM `secrets.Box`，凭据不进 LLM 上下文（02 号 §六） | 沿 connector credentials_encrypted，不新造机制 |
| 平台托管 MCP 插件（校订新增输入源） | `internal/connector/plugin.go`：k8s/ssh/devops 由进程内 Go MCP 插件承载（loopback `/connectors/{id}/mcp`） | 同为可收编对象——Embassy 输入面=外部 mcp 连接器＋托管插件连接器 |

**明确不引入**：官方 `a2a-go` SDK（P3，自研栈无双栈）；Embassy 侧 MCP 客户端选型两案对比见 D4（校订：原文单一选官方 go-sdk，与既有 mark3labs/mcp-go v0.43.0＋eino-ext mcp 工具组件冲突）。

## 3. 目标与非目标

### 3.1 目标（按优先级）

- **G1（P0，首个落点）**：单个 MCP server 收编为单个 A2A 成员，在 agent_as_tool 轨完成"协调者 → Embassy 成员 → MCP tools/call → artifact 回传"全闭环——多 agent 协作复杂任务处理的最小真实链路（产物为标准外部成员，REQ-623 @ 点名天然可及）。
- **G2（P1）**：多 MCP server 批量收编；MRTR 多轮对偶；收编生命周期同步（源连接器禁用/删除 → 成员自动下线）。
- **G3（P2）**：workflow / transfer 轨消费 Embassy 成员（REQ-446 面自动生效）；上下文多轮句柄；SSE 进度事件对接 external.audit（REQ-428）。
- **G4（P3，可选）**：抽独立仓库；Market 抢单接入（Hub 分析 §2.2 补法一）。

### 3.2 非目标

- 不做 MCP server 的开发或托管（只做客户端收编；托管面已在 `connector/plugin.go`）。
- 不做 A2A → MCP 反向包装（Consulate，另行立项）。
- 不做 LLM 驱动的任务→工具自动规划（P1 原则；远期可选，挂 chat 包能力）。
- 不改三轨编排、不改 a2a 包既有对外行为。

## 4. 总体架构

```
┌──────────────────────────── 平台 backend ────────────────────────────┐
│                                                                      │
│  chat（三轨编排，零改动）                                              │
│      │  委派 message/send（既有 a2a 客户端 client.go）                 │
│      ▼                                                               │
│  ┌────────────────────────────── Embassy ──────────────────────────┐ │
│  │                                                                  │ │
│  │  ┌─────────────┐  ┌──────────────┐  ┌────────────┐ ┌──────────┐│ │
│  │  │ Cataloger   │  │  Runtime     │  │  Bridge    │ │Registrar ││ │
│  │  │ 目录器       │  │  A2A 端点    │  │  执行桥     │ │ 注册器    ││ │
│  │  │ tools/list  │  │  /api/a2a/   │  │  tools/call│ │ a2a kind ││ │
│  │  │ → skills    │  │  embassy/    │  │  状态映射   │ │ 连接器    ││ │
│  │  │ → AgentCard │  │  {memberID}  │  │  脱敏      │ │ 生命周期  ││ │
│  │  └──────┬──────┘  └──────┬───────┘  └─────┬──────┘ └────┬─────┘│ │
│  │         └─────────┬──────┴─────────┬──────┴─────────────┘      │ │
│  │                   │   内部接口（P4 依赖收敛）                    │ │
│  └───────────────────┼──────────────────┼──────────────────────────┘ │
│                      ▼                  ▼                            │
│           store（connector 表）        MCP Client（选型见 D4）        │
│           card_json / tools_json      stdio / Streamable HTTP        │
│                                     ↓                                │
│                          存量 MCP Server(s) ＋ 托管插件连接器          │
└──────────────────────────────────────────────────────────────────────┘
```

**数据流一句话**：Cataloger 读 mcp 连接器 → 生成 card/skills → Registrar 写回一条 a2a kind 连接器（url 指向 Embassy 端点）→ 编排侧照常委派 → Runtime 接 task → Bridge 调 tools/call → 结果包 artifact → task 终态。

## 5. 核心设计决策

| # | 决策 | 选择 | 理由与备选 |
|---|------|------|-----------|
| D1 | 组件形态 | backend 内包 `internal/embassy`，经接口依赖外部 | 先落地后抽库；备选"独立 go.work module"徒增跨模块成本，否决 |
| D2 | 对外暴露方式 | Embassy 复用 backend HTTP 面新挂路由组 `/api/a2a/embassy/{memberID}`（协议处理沿 a2a.HandleRPC wire 形态），每收编成员一卡一端点 | 沿"每智能体一卡一端点"惯例；备选"connector kind 内嵌 mcp2a2a"侵入装配判定，违反 P2。⚠ 与 REQ-624 自环防护的交互见 R6 |
| D3 | 注册方式 | Registrar 自动注册 a2a kind 连接器：经 store 既有建连器路径创建（沿用其 id 生成）；连接器与源的关联放 `config_json.embassy = {managed_by: "embassy", source_connector_id}`，不编码进 id | 产物即一等公民；健康检查/凭据/启停继承连接器体系。校订：原文复合 id `embassy:{mcpConnectorID}` 有 URL/前端对 id 形态假设的风险，改指针关联 |
| D4 | MCP 客户端 | **两案，立项时核实后定**：案 A（默认推荐）复用既有 `mark3labs/mcp-go v0.43.0` 客户端面——零新依赖、与 mcp 连接器同栈（P4）；案 B 引官方 `modelcontextprotocol/go-sdk`——2026-07-28 特性（含 MRTR）跟进更紧，但构成第二套 MCP 栈 | 校订：原文单一选 B 与既有栈冲突。关键变量=mcp-go v0.43.0 对 2026-07-28 MRTR（`resultType: input_required`）的支持度——P0 单轮 tools/call 两案均可行；P1 MRTR 对偶若 mcp-go 不支持，届时切 B 或等其跟版（02 号 §8.2.1/§8.2.2 全局评估同题） |
| D5 | 多工具语义鸿沟 | **声明式 main_tool**：收编配置显式指定主工具（默认=server 恰有一个工具时自动取用），card skills 只声明该主工具 | 确定性、零幻觉；LLM 自动路由列为远期可选（§3.2） |
| D6 | 状态映射 | task: submitted→working→completed/failed/canceled ↔ tools/call 同步往返；MRTR input_required ↔ A2A input-required + Resume（P1） | 与 REQ-443 既有语义闭环对偶，零新增状态机（§7） |
| D7 | 安全边界 | 凭据沿 connector credentials_encrypted；错误外发沿 sanitizeExternalError（REQ-444）脱敏；端点鉴权沿全局 accessAuth（REQ-369 口径） | 不新造安全机制；Embassy 端点仅平台内部路由可达 |

## 6. 模块设计

`backend/internal/embassy/` 四个子模块＋接口草案：

```go
package embassy

// MemberSpec 一次收编的声明式配置（源连接器 + 映射规则）。
type MemberSpec struct {
    MCPConnectorID string        // 源：kind=mcp 连接器（含托管插件连接器）
    MainTool       string        // D5：主工具名；空=要求 server 恰有一个工具，否则收编报错
    DisplayName    string        // 对外成员名（card.name）
    SkillDesc      string        // skill 描述（人话，进 card.skills[0].description）
    Timeout        time.Duration // tools/call 超时；默认沿平台外部调用超时
}

type Cataloger interface {
    // Build 拉取 MCP server 的 serverInfo + tools/list，
    // 校验 MainTool 存在性，产出 card 草稿与工具签名快照（存 tools_json）。
    Build(ctx context.Context, spec MemberSpec) (*AgentCardDraft, error)
}

type Runtime interface {
    // Serve 在 /api/a2a/embassy/{memberID} 暴露成员端点（协议面=a2a 包
    // v1 子集同款：message/send 异步任务化 / tasks/get / tasks/cancel + card）。
    // 任务落 a2a_task 表，沿既有保留窗口与重启对账。
    Serve(memberID string) error
}

type Bridge interface {
    // Invoke 把一次任务文本翻译为 tools/call：
    //   P0：整段任务文本 → 主工具的声明入参槽（§7.2）；
    //   P1：识别 MRTR input_required → 触发 A2A input-required。
    // 返回前经 sanitizeExternalError 同口径脱敏。
    Invoke(ctx context.Context, memberID, taskText string) (result string, err error)
}

type Registrar interface {
    // Enroll 幂等收编：建/更 a2a kind 连接器（config_json.embassy 关联源），
    // card_json/tools_json 回写，testConnector 健康检查。
    Enroll(ctx context.Context, spec MemberSpec) (memberID string, err error)
    // Sync 生命周期对账：源连接器禁用/删除/配置漂移 → 成员同步下线/重建。
    Sync(ctx context.Context) error
}
```

**依赖规则（P4）**：embassy 包 import 仅允许 `internal/a2a`（协议类型）、MCP client 库（D4 选型）、标准库；store 与 MCP 连接器访问经构造注入的窄接口（`ConnectorStore`、`MCPDialer`）。chat/a2a 侧对 embassy 无感知。

## 7. 映射规则详表

### 7.1 Card 映射（Cataloger）

| A2A Card 字段 | 来源 | 说明 |
|---------------|------|------|
| name | spec.DisplayName（默认 `mcp:{源连接器名}`） | |
| description | MCP serverInfo.title/instructions + spec.SkillDesc | 人话可检索 |
| skills[0] | 主工具 name/description 翻译 | P0 仅一个 skill；工具 JSON Schema 摘要附 `skills[0].tags` |
| capabilities.streaming | false（P0/P1，如实标注，P5） | SSE 进度为 P2（REQ-442 面） |
| url | Embassy 端点 `/api/a2a/embassy/{memberID}` | |
| provider/securitySchemes | 沿平台 card 丰富化口径（REQ-444 批） | |

### 7.2 任务文本 → tools/call 入参（P0，确定性翻译）

- 主工具入参 schema 中**恰有一个必填 string 槽**：整段任务文本直填该槽（最常见形态：query/prompt/input 类工具）。
- schema 有多个必填槽且非单 string：**收编校验直接失败**（Build 报错），提示改用 main_tool 或升级 P2 的声明式槽位模板（仍非 LLM）。
- 返回值：文本内容（text 块拼接）→ task artifacts；结构化结果 JSON → 序列化为文本 artifact，`structuredContent` 原样保留在 data part（P1）。

### 7.3 错误映射

| MCP 侧 | A2A wire | 备注 |
|--------|----------|------|
| 工具执行错误 / isError=true | task=failed，status.message=脱敏后原因 | 沿 sanitizeExternalError（REQ-444/M240） |
| 连接失败/超时 | task=failed（连接器 status_detail 同步降级标记） | 与 testConnector 健康态联动 |
| 用户取消 | tasks/cancel → bridge context cancel | 复用 a2a 包 cancel 语义（REQ-441 取消可靠性） |
| MRTR input_required | task=input-required（P1） | 见 7.4 |

### 7.4 MRTR 多轮对偶（P1 亮点）

MCP 2026-07-28 多轮请求（`resultType: "input_required"`，客户端补 `inputResponses` 重试）与平台 REQ-443 的 A2A input-required 生产 + Resume 答案往返**语义同构**：

```
MCP: tools/call → result{resultType: input_required, prompt}
A2A: task → state=input-required, status.message=prompt
用户补答 → A2A Resume（答案往返） → Embassy 翻译为 inputResponses 重试 tools/call
       → 终态回写 task
```

Embassy 在 member 级维护（taskID → MCP 调用句柄）映射，重试走同一连接；句柄随 task 终态淘汰（沿既有 evict 治理，REQ-445）。

## 8. 关键时序

### 8.1 收编（配置面）

```
用户(连接器页)      Embassy(Cataloger+Registrar)      store         MCP Server
    │ 配置 MemberSpec     │                              │               │
    ├────────────────────→│ tools/list ─────────────────────────────────→│
    │                     │←─ serverInfo+tools ──────────────────────────│
    │                     │ 校验 MainTool → card 草稿       │              │
    │                     │ Enroll: 建 a2a 连接器 ────────→│               │
    │                     │ testConnector 健康检查 ───────────────────────→│
    │←─ 收编成功(memberID)─┤ card_json/tools_json 回写 ←────│               │
```

### 8.2 委派执行（运行面，编排侧全程无 Embassy 感知）

```
协调者(chat 三轨)   a2a 客户端(client.go)   Embassy(Runtime)     Bridge        MCP Server
    │ 委派 external 成员 │                      │                  │             │
    ├──────────────────→│ message/send ───────→│ 建 task(working)  │             │
    │←─ 立即回 taskID ───┤                      ├─────────────────→│ tools/call →│
    │                    │                      │                  │←─ result ───│
    │                    │                      │←─ 文本/脱敏 ───────┤             │
    │                    │ tasks/get ─────────→│ completed+artifact│             │
    │←─ 轮询/流式终态 ────┤                      │                  │             │
```

失败路径：Bridge 出错 → task=failed + status.message（脱敏）→ 沿 REQ-319 降级回喂口径给协调者；过程事件沿 REQ-428 `external.audit` 入时间线。

## 9. 存储与配置

- **零新表**：收编配置（MemberSpec）存源 mcp 连接器 `config_json.embassy` 键；产物存 a2a kind 连接器 `card_json`/`tools_json`＋`config_json.embassy` 指针（managed_by + source_connector_id，见 D3）；任务存 `a2a_task` 表。
- **零 DDL**：kind 白名单已含 a2a；无新列。
- 版本化：MemberSpec 变更 → 重新 Build → card_json/tools_json 原位更新（沿 testConnector 回写机制），不留多版本。
- **同步窗口对账**（Sync）：启动时＋源连接器变更时扫描 `config_json.embassy.managed_by='embassy'` 的产物连接器，核对源存在性与健康态。

## 10. 目录结构与依赖

```
backend/internal/embassy/
├── embassy.go        // 包注释、MemberSpec、装配入口（New(...)）
├── catalog.go        // Cataloger：serverInfo/tools/list → card 草稿、MainTool 校验
├── runtime.go        // Runtime：/api/a2a/embassy 路由、task 生命周期（沿 a2a wire 形态）
├── bridge.go         // Bridge：入参槽翻译、tools/call、MRTR、脱敏
├── registrar.go      // Registrar：Enroll/Sync、连接器 upsert、健康检查联动
└── catalog_test.go / bridge_test.go / runtime_test.go / registrar_test.go
```

- 新增依赖：案 A 零新增（复用 mcp-go）；案 B `github.com/modelcontextprotocol/go-sdk`（D4 核实后定）。
- 复用：`internal/a2a`（协议类型）、`internal/store`（经注入接口）、既有测试基建（headless 冒烟框架，16 号口径）。

## 11. 实施路线图

> REQ 编号说明：以下为工作包建议，**编号以 18 号注册表立项时实取为准，commit 前 fetch 防撞号**；每包独立可交付、可冒烟，沿"改动即 commit（只 add 实际路径）"纪律。

| 里程碑 | 内容 | 验收锚点 |
|--------|------|----------|
| **M0 翻译内核（纯函数）** | Cataloger card 生成 + Bridge 入参槽翻译 + 错误映射，全单测（注入假 MCP server） | 卡片字段/翻译规则/脱敏全覆盖；不碰网络与库表 |
| **M1 最小闭环（G1）** | Runtime 端点 + Registrar 幂等注册 + 单 MCP server 收编 + agent_as_tool 轨委派打通 | 冒烟：协调者 → Embassy 成员 → 工具结果回传；三轨侧零 diff（P2 可测） |
| **M2 治理完备（G2）** | Sync 生命周期对账 + MRTR 对偶（D4 定案）+ 多 server 批量收编 + 连接器页收编操作入口 | 源连接器删除→成员下线；input-required 往返跑通 |
| **M3 编排纵深（G3）** | workflow/transfer 轨接入 + 上下文句柄 + SSE 进度对接 external.audit | 三轨全轨冒烟；长任务可观测 |
| **P3（可选）** | 抽独立仓库（§14）；Market 抢单实验 | 依赖收敛验证：embassy 无 chat 内 import |

## 12. 测试与验收

- **单测矩阵**（沿 `internal/a2a` 测试风格，8 文件先例）：
  - catalog：唯一工具自动收编 / 多工具+未声明 main_tool 报错 / schema 无单 string 槽报错 / serverInfo 缺失降级。
  - bridge：直填槽 / isError 映射 failed / 超时 / cancel 传播 / 脱敏断言（沿 REQ-444 口径）。
  - runtime：task 状态机 wire 形态与 a2a 包对偶 / a2a_task 落库 / 终态淘汰 / 重启对账标 failed（REQ-445）。
  - registrar：幂等 Enroll / 源连接器删除→Sync 下线 / testConnector 失败→status_detail。
  - MRTR：input-required 生产→Resume 重试→终态（P1）。
- **冒烟（headless，16 号口径）**：M1 起每里程碑一条断言链——`收编 → 目录可见 → 委派 → 结果含工具输出 → task 终态合规`；截图留本地 `smoke/`。
- **架构守护断言（P2 可测化）**：import 检查——`chat`/`workflow` 包不得 import `embassy`；`embassy` 不得 import `chat`。

## 13. 风险与对策

| # | 风险 | 影响 | 对策 |
|---|------|------|------|
| R1 | MCP server 异构（入参 schema 千奇百怪） | 翻译失败率高 | D5 收编校验前置失败（fail fast），提示选主工具；P2 声明式槽位模板扩大覆盖 |
| R2 | 长任务阻塞 | tools/call 无进度，SSE 空窗 | P0 如实标注 streaming=false；超时 + cancel 可达（D7）；P2 进度事件（MCP logging → A2A SSE） |
| R3 | Embassy 端点成单点 | 收编成员全部不可委派 | 端点随 backend 进程生命周期（故障域=backend 本身）；健康检查联动连接器 status；编排侧沿 REQ-319 降级回喂 |
| R4 | MCP SDK 版本漂移 | 翻译层失效 | D4 案 B 官方 SDK 跟版 / 案 A 随 mcp-go 跟版；bridge 隔离协议细节（MCPDialer 窄接口），升级限于单包 |
| R5 | 双写不一致（源连接器 vs 收编成员） | 目录脏数据 | Sync 对账 + `managed_by` 标记；Enroll 幂等；禁止手工编辑 managed 连接器（连接器页只读展示） |
| R6（校订新增） | **与 REQ-624 自环防护相撞**：Embassy 产物 a2a 连接器的 url 指向本平台（环回主机＋本平台端口＋`/api/a2a/` 前缀）——恰是 REQ-624（📋，01 §3.32）自环拒绝的识别面；且 Embassy 端点被外部 a2a 客户端直连时无此问题，但收编连接器走 platform→platform 环路 | 收编连接器创建即被拒 / 告警噪音 | REQ-624 实现预留 `managed_by=embassy` 豁免面（Sync 管辖的受控内环，非用户误配）；Embassy 立项时与 REQ-624 对齐落地顺序；02 号 §8.4 代理 agent 的二环风险同源不同向，一并考虑 |
| R7（校订新增） | 双 MCP 栈依赖（若 D4 选案 B） | 维护面翻倍 | 默认案 A 复用 mcp-go；案 B 仅在 MRTR 支持核实不支持且 P1 必需时引入，并与 02 号 §8.2.2 全局迁移评估合并决策 |

## 14. 演进：抽独立仓库路径

P4 依赖收敛已预埋抽库条件，触发时机=M2 稳定后或出现第二个消费方：

1. `internal/embassy` → 独立 module `a2a-embassy`（go.work 收编 → tag v0.1）。
2. 窄接口反向实现：`ConnectorStore`、`MCPDialer` 由消费方注入；协议类型依赖收窄为 a2a 包抽出的公共 wire 类型包。
3. 独立部署形态（可选）：Embassy 作为独立进程服务多平台——card 端点公网化 + 签名 card（A2A v1.0 JWS）+ 跨组织鉴权。
4. 远期：Consulate 反向适配（A2A 成员包装为 MCP Server，服务 IDE/桌面宿主）；对接 IETF task-discovery（任务池 pull 化）。

---

## 附 A：与既有档/需求的关系

- [02 外部Agent协作实现方案](02_外部Agent协作实现方案.md) §八：本方案是 §8.2.2（MCP SDK 评估）、§8.3.3（语义鸿沟）的工程化展开；§8.4 代理 agent（REQ-625）与本组件**一进一出对偶**——Embassy 把外部 MCP 能力收编进来，代理 agent 把平台 Agent 整体外接出去。
- 场景消费面：[多agent协作场景设计](多agent协作场景设计.md)（S1 一人舰队）——本方案是其 §1.1「编外成员」的实现路径，其 §6 依赖清单将 Embassy M1 列为实施第一批次。
- REQ-622 本地工具反连网关（122 号方案档）：其 L4 产物=mcp kind 连接器，正是 Embassy 的输入面——本地工具经"本地 Hub → mcp 连接器 → Embassy → A2A 成员"逐级升格进协作网。注意"Hub"一词两义：本文配套《Hub 架构分析》指控制面（Registry/Market），REQ-622 指本地工具聚合面，按语境区分。
- REQ-623 @ 点名：Embassy 产物为标准 a2a 外部成员，mention 装配天然可及（外部成员名命中即委派），无需 Embassy 侧任何适配。
- 协议事实源：[A2A_MCP协议研究](A2A_MCP协议研究.md)（MCP 2026-07-28 / A2A v1.0.1），本文不重复。

## 附 B：校订记录（2026-11-12，对照仓库实查；Coze 原件→本文）

| # | 原文 | 校订 | 依据 |
|---|------|------|------|
| 1 | 审批闸门 -32004 归 REQ-444；card 脱敏归 REQ-444 | -32004=REQ-443/M239（a2a.go:166）；脱敏=REQ-444/M240（a2a.go:448，仅用于 failed ErrorText） | 代码注释实查 |
| 2 | D4 单一选型官方 MCP go-sdk（"唯一新增重依赖"） | 改两案（案 A 复用 mcp-go 默认推荐 / 案 B 官方 SDK 条件引入）——实查 go.mod 已有 mark3labs/mcp-go v0.43.0＋eino-ext mcp 组件，选 B 即双栈违 P4 | go.mod:8-9 |
| 3 | D3 产物连接器 id=`embassy:{mcpConnectorID}` 复合 id | 沿用既有建连器路径 id 生成；关联放 config_json.embassy 指针 | connectors.go Connector 结构（id 为独立列，无复合形态先例） |
| 4 | "沿 a2a 包 serve 口径" | 明确=api/server.go 路由组＋a2a.HandleRPC wire 形态（a2a.go:170 起，各行号见 §2） | server.go:456、a2a.go 实查 |
| 5 | "external_member_agent.go（REQ-446）" | 正确保留；补全桥面=external_member_agent.go＋assembler.go:894＋a2a_member.go:89/118 | chat 包实查 |
| 6 | —（未提及） | 新增 R6：与 REQ-624 自环防护的豁免交互；新增输入源=托管插件连接器（connector/plugin.go）；新增组合关系：REQ-622 L4 输出面、REQ-623 mention 天然可及 | 02 号 §8.1.5/§3.3、19 号索引 |
| 7 | a2a 包"6 个测试文件" | 8 个（资料档原文不改，本档按当前实查） | ls internal/a2a |

## 附 C：来源与 AIGC 标识（Coze 原件）

```
AIGC:
    Label: "1"
    ContentProducer: 001191110102MACQD9K64018705
    ProduceID: 3559570444136323_0-drive/220702462725908132/多智能体Hub架构分析_20261112/Embassy架构设计方案.md
    ReservedCode1: ""
    ContentPropagator: 001191110102MACQD9K64028705
    PropagateID: 3559570444136323#1794451239899
    ReservedCode2: ""
```

> 原件由 Coze AI 生成（2026-11-12），本文为其校订实施版；遵循《人工智能生成合成内容标识办法》保留标识。
