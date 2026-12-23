// 与后端 §5 模型对齐的前端类型

export interface Agent {
  id: string
  name: string
  description: string
  instruction: string
  model_conn_id: string | null
  /** REQ-452/M248：备援模型连接清单（主连接持续失败时按序切换；空=不启用故障转移） */
  model_failover_conn_ids?: string[] | null
  temperature: number | null
  max_tokens: number | null
  max_iteration: number
  /** REQ-319 A2：作为项目成员被委派调用时的单次执行超时秒数（0=不限）；超时降级回喂协调者 */
  delegate_timeout_seconds?: number
  /** REQ-14：agent 级工具审批策略（''=关闭 | 'danger' 危险档 | 'all' 全部审批；会话级可覆盖）——REQ-219 顺修前端类型缺字段 */
  tool_approval?: string
  /** REQ-231②：审批豁免清单（danger/all 档下免审工具名） */
  approval_exempt?: string[]
  /** REQ-231③：审批挂起超时（小时；0=不限） */
  approval_timeout_hours?: number
  /** REQ-232/M59：agent 级 hooks 配置（fetchGuard 启停 + 自定义 deny 规则；缺省=全默认） */
  hooks?: { fetch_guard_disabled?: boolean; deny_rules?: { name: string; tool_pattern: string; args_pattern?: string; reason?: string }[] }
  tools: string[]
  skills: string[]
  mcp_servers: { name: string; url: string }[]
  runtime_backend: string
  /** M13 §6.16：推理后端（eino-adk 自研默认；claude-code/opencode/aider 外部 CLI） */
  inference_backend: string
  // REQ-137：非内置后端登记的原 logo 图标 URL（未配置回退默认图标）
  logo_url?: string
  /** M10/10b：docker 沙箱资源限制（runtime_backend=docker 时生效；空/0 = 默认 512m/1CPU） */
  sandbox_memory?: string
  sandbox_cpus?: number
  /** REQ-131/M18：对外 MCP 服务化（enabled/token/tool_name；token 为 Agent 级 Bearer） */
  mcp_serve?: { enabled: boolean; token?: string; tool_name?: string }
  /** M28/REQ-170：伴生本体开关（REQ-216 起为派生只读——companion_ontology_id 非空即开启） */
  companion_ontology?: boolean
  /** REQ-216①：伴生本体绑定（可空引用；空=未开启。开启交互=选择/一键创建空本体） */
  companion_ontology_id?: string
  /** REQ-186：内置助手标记（智能体列表分区置顶、内置徽标、无配置入口） */
  is_builtin?: boolean
  /** REQ-187：伴生本体配置增强 */
  companion_extract_hint?: string
  companion_extract_conn_id?: string
  /** REQ-303 C1：抽取高级配置 JSON（win_msgs/win_chars/max_windows/temperature；空=env 默认） */
  companion_extract_cfg?: string
  companion_auto_threshold?: number
  /** REQ-201/M37：上下文预算档位（'' = 标准档；compact 紧凑 / standard 标准 / full 完整不限量） */
  context_mode?: string
  /** REQ-396/M192：上下文压缩策略（空=本智能体模型 | off=仅剪枝 | 连接 id=低成本摘要） */
  compact_policy?: string
  /** REQ-202/M38：工作目录（文件原语安全根，SafeJoin 约束；空=仅项目会话文件工具） */
  work_dir?: string
  /** REQ-202/M38：verify_on_stop 验证命令（空=不验证；失败标记 verify_failed） */
  verify_command?: string
  /** REQ-214/M46：连接器授权白名单（实例 id 数组；agent 级最小权限第一层） */
  connectors?: string[]
  /** REQ-360/M161：对话建本体能力开关（''=关 | 'guided'=访谈 | 'quick'=快速）——
   *  开启时装配自动并入 ontochat_* 四工具+注入内置纪律段；产出清单见侧板分区 */
  onchat_mode?: string
  /** REQ-366/M164：本体操作工具能力开关（false=关 | true=开启）——开启时挂载本体的会话
   *  装配自动并入 facade 13 件扩展工具（spec CRUD/校验/CQ 基准）；写类入 danger 档审批 */
  onto_ops?: boolean
  /** REQ-630-041f/M438：主机命令执行显式开关（false=关〔默认，存量零变化〕| true=进程内装配
   *  run_command/job_* 四工具）——**非沙箱**：仅开关+绑定目录+审批 danger/all 三前置+cmdGuard 兜底 */
  host_exec?: boolean
  /** REQ-632-98e1/M440：平台基础 harness 提示词开关（缺省开——系统提示词前置平台内置四段；false=回归存量） */
  use_base_prompt?: boolean
  /** REQ-633-3e1c/M441：外部运行时文件系统访问开关（默认关——开则外部 ACP 后端以绑定目录为 cwd，
   *  workspace-write 预设+越权经 request_permission 回平台审批；**非沙箱**受信控制器定位） */
  external_fs_access?: boolean
  created_at: string
  updated_at: string
}

/** REQ-214/M46：外部连接器（统一 agent 连接外部能力的产品抽象；凭据服务端加密绑定，永不回传） */
export interface Connector {
  id: string
  kind: 'mcp' | 'kubernetes' | 'ssh' | 'a2a' | 'cli' | 'stdio' | 'devops'
  name: string
  description: string
  config: Record<string, unknown>
  has_credentials: boolean
  status: 'unknown' | 'ok' | 'error'
  status_detail: string
  /** REQ-214 P2：工具名清单（test 落库；授权前知情） */
  tools: string[]
  /** REQ-214 P2：最近一次连接测试时间（状态时效性） */
  tested_at?: string
  /** REQ-416/M212：a2a 注册握手的 agent card / REQ-426：cli 注册探测 cli-probe 载荷（只读预览） */
  card?: Record<string, unknown>
  /** REQ-429/M225：成员能力画像（技能/在环性/成本档——连接器面呈现+协调者路由信号） */
  profile?: Record<string, unknown>
  is_builtin: boolean
  refs: string[]
  created_at: string
  updated_at: string
}

/** REQ-418/M214：协议面——外部 A2A 智能体卡片条目（/api/a2a/cards） */
export interface A2aCardEntry {
  agent_id: string
  name: string
  is_builtin: boolean
  card: Record<string, unknown>
}

/** REQ-418/M214：协议面——A2A 任务行（/api/a2a/tasks，a2a_task 投影+终态产物/错误） */
export interface A2aTaskInfo {
  id: string
  context_id: string
  agent_id: string
  state: string
  timestamp: string
  created_at: string
  updated_at: string
  artifact_text?: string
  error_text?: string
}

/** REQ-131/M18：mcp-serve 管理端点返回（Token 掩码 + 调用示例） */
export interface McpServeInfo {
  enabled: boolean
  tool_name: string
  endpoint: string
  token_mask?: string
  curl?: string
  configured: boolean
}

/** M13 §6.16：推理后端探测状态（GET /api/inference-backends） */
export interface InferenceBackendStatus {
  name: string
  available: boolean
  version?: string
  path?: string
  reason?: string
  default: boolean
  /** REQ-450：安装引导（复杂形态后端引导安装不代为安装） */
  install_cmd?: string
  install_docs?: string
  install_note?: string
  /** REQ-670：托管安装态（单二进制形态后端透出；缺省=不支持一键安装走引导） */
  install?: ManagedInstallInfo
  capabilities: {
    chat: boolean
    stream: boolean
    skills_mode: 'tools' | 'instruction' | 'none'
    mcp_mode: 'tools' | 'instruction' | 'none'
    agent_as_tool: boolean
    workflow: boolean
    resume: boolean
  }
}

/** REQ-670：托管安装态（一键安装/进度/卸载） */
export interface ManagedInstallInfo {
  installable: boolean
  state: 'absent' | 'installing' | 'installed' | 'error'
  /** 将安装的 pin 版本（前端按钮展示） */
  pinned?: string
  progress?: number
  version?: string
  path?: string
  error?: string
}

export interface Project {
  id: string
  name: string
  description: string
  collab_mode: string
  workflow_mode: string
  constraints: string
  agent_ids: string[]
  coordinator: string
  /** REQ-101：绑定的本地目录（绝对路径；空串 = 未绑定） */
  local_dir: string
  /** REQ-550/M357 可选归属工程（空 = 未归属；新会话经项目层转发工程默认值；wire 键随 T3 切换） */
  engineering_id?: string | null
  /** REQ-613-b6cc/M421-b6cc 计数尾列（121 号 §4.5-①，项目会话数）——工作区总览名下项目卡数据源 */
  conv_count?: number
  created_at: string
  updated_at: string
}

// ---- M12 项目本地目录（REQ-101/102/103）----

/**
 * 目录检测结果（POST /api/projects/validate-dir；REQ-133 分字段直连）。
 * 前端逐字段渲染，不按本机 OS 规则推断路径形态：
 * - format_ok：路径为绝对形态（跨运行时口径）；
 * - reachable：路径形态与部署主机一致——false（远程部署，如 Linux 后端 + Windows 本机目录）时
 *   存在性未校验，exists/is_dir 为 null，不得显示「不存在/非目录」。
 */
export interface DirValidation {
  format_ok: boolean
  reachable: boolean
  exists: boolean | null
  is_dir: boolean | null
  is_git: boolean
  git_branch?: string | null
  git_commit?: string | null
  git_dirty?: boolean | null
  error?: string | null
}

/** 目录条目（GET /api/projects/{id}/dir-files） */
export interface ProjectDirEntry {
  name: string
  is_dir: boolean
  size: number
  mod_time: string
  /** git porcelain 状态（M/A/??/D 或语义词）；非 git 或未跟踪为空 */
  git_status?: string | null
}

/** REQ-586/M401：对话产物元数据（project_file 表——file_id 反查供存笔记本 content 链） */
export interface ProjectFile {
  id: string
  project_id: string
  conversation_id?: string
  name: string
  path: string
  size: number
  mime?: string
  source: string
  created_at?: string
}

export interface ProjectDirListing {
  path: string
  entries: ProjectDirEntry[] | null
}

// ---- M12 REQ-102 深度版：Git 视图（提交历史 / 分支 / 变更明细）----

/** 提交历史条目（GET /api/projects/{id}/git-log） */
export interface GitCommit {
  hash: string
  short: string
  author: string
  date: string
  subject: string
  /** decorations：HEAD -> main / origin/main / tag: x（去掉 HEAD -> 前缀） */
  refs?: string[]
  /** 父提交 ≥2 即合并提交 */
  merge?: boolean
}

/** 分支条目（GET /api/projects/{id}/git-branches） */
export interface GitBranch {
  name: string
  current: boolean
  is_remote: boolean
  short_commit: string
  date: string
}

/** 变更文件（numstat；add/del = -1 表示二进制或合并提交无统计） */
export interface GitFileChange {
  path: string
  add: number
  del: number
}

/** 工作区未提交变更（porcelain 状态码 + numstat） */
export interface GitWorkingFile {
  path: string
  code: string
  staged?: boolean
  add?: number | null
  del?: number | null
}

export interface Conversation {
  id: string
  scope: 'agent' | 'project'
  agent_id: string | null
  project_id: string | null
  /** REQ-548/M355 工程归属（REQ-638-cf06 T3 wire 键自 workspace_id 切换；NULL=无归属；删工程 SET NULL）。
   *  非空且 scope=agent = 任务绑定会话（智能体页隐藏，D11） */
  engineering_id?: string | null
  /** 任务反向指针（REQ-636/637；非空=任务绑定会话——运行联动与项目页任务徽标依据） */
  task_id?: string | null
  title: string
  kb_id: string | null
  enable_kb: boolean
  runtime_profile_id: string | null
  /** REQ-619/M427 本体运行方案多选（JSON 数组；undefined=未显式设置回落单值，[]=显式清空，非空=多选集合） */
  runtime_profile_ids?: string[] | null
  ontology_enabled: boolean
  /** 会话级技能开关（后端列待跟进；前端按 `?? true` 兼容默认开） */
  enable_skills?: boolean
  /** 中断挂起信息 JSON（M11 收尾：ask_human 等待答复；空 = 无挂起） */
  interrupt_state?: string | null
  /** REQ-558/M365：pause 安全点挂起（{checkpoint_id,run_id,paused_at} JSON——phase=paused 数据源） */
  pause_state?: string | null
  /** REQ-135②：对话级工具审批覆盖（空=跟随智能体级 | on | off） */
  tool_approval?: string | null
  /** REQ-291：会话级模型连接覆盖（空=跟随智能体默认；合并序 请求级 > 会话级 > 智能体默认） */
  model_conn_id?: string | null
  /** REQ-393/M189：会话级上下文预算档覆盖（空=跟随 Agent 级 | compact/standard/full；合并序 会话>Agent>全局） */
  context_mode?: string | null
  companion_ontology_id?: string | null
  top_k: number
  min_score: number
  /** REQ-202 todo_write 机器侧清单（[{"title","status"}]；最近一次写入的快照——会话顶部的常驻卡已于 REQ-668 退役，
   *  对话流的清单按轮从 tool.result 事件推导；本字段仍是导出/状态快照等读模型的数据源） */
  todo_json?: string | null
  /** REQ-668 最近一次写入 todo_json 的运行 id（''=归属未知）；非本次运行所写=已封存（patch 不继承） */
  todo_run_id?: string
  created_at: string
  updated_at: string
}

export interface Message {
  id: string
  conversation_id: string
  role: 'user' | 'assistant' | 'system' | 'tool'
  content: string
  meta?: string
  created_at: string
}

export interface ModelConnection {
  id: string
  name: string
  conn_type: 'chat' | 'embedding'
  protocol: string
  base_url: string
  model_name: string
  api_key_hint: string
  has_key: boolean
  enabled: boolean
  is_default: boolean
  /** REQ-148 供应商分组 ID（分组标识与 BaseURL 解耦，同供应商可多实例） */
  provider_group_id?: string
  /** REQ-148 组别名快照（List/Get 联查返回，展示层用；仅显示不改真名） */
  provider_alias?: string
  /** REQ-631-2cea/M439：上下文窗口声明（tokens；空=按模型名预设回落，未知 128k） */
  context_window_tokens?: number
  created_at: string
  updated_at: string
}

/**
 * 自动发现模型（ASSUMED 后端契约，接口可能尚未就绪）：
 * POST /api/model-connections/{anchorId}/list-models
 * 后端解密锚点连接的 Key，调用其 OpenAI 兼容的 GET {base_url}/models，返回可用模型 id 列表。
 */
export interface ProviderModelList {
  models: string[]
}

/**
 * 使用统计（ASSUMED 后端契约，接口可能尚未就绪）：
 * GET /api/stats/usage?group_by=model|agent|project
 */
export type UsageGroupBy = 'model' | 'agent' | 'project' | 'member' // REQ-557/M364：过程账本成员维度

export interface UsageRow {
  key: string
  label: string
  calls: number
  prompt_tokens: number
  completion_tokens: number
  total_tokens: number
}

export interface UsageStats {
  rows: UsageRow[]
}

/** SSE 平台事件（方案 §7 统一协议） */
export interface PlatformEvent {
  type: string
  run_id?: string
  ts?: string
  data?: any
}

/** run_event 持久化事件（GET /conversations/{id}/events，历史时间线回放） */
export interface RunEventDTO {
  id: string
  conversation_id: string
  run_id: string
  type: string
  data?: string
  created_at: string
  /** REQ-224/M52：事件契约版本（后端本就返回；REQ-555 导出文件同形状零变换） */
  schema_version?: number
  /** REQ-657-2230：合并事件（父任务全家的过程线）里的所属任务与节点；普通会话事件没有 */
  task_id?: string
  node_id?: string
  node_title?: string
}

// ---- M6 知识库（02 文档 §5.1/§6.9/§8） ----

export interface KnowledgeBase {
  id: string
  name: string
  description?: string
  /** REQ-451：平台官方库标注（platform-knowledge 平台知识库，后端按名称单源判定） */
  official?: boolean
  /** REQ-667-fef4：内置 wiki 库标注（平台手册 Wiki，后端按名称单源判定） */
  built_in_wiki?: boolean
  /** M14 D-KB4 双子模块 + REQ-246 第三类型：rag | graphrag | wiki（KB-11 起为展示页签默认；老数据缺省 = rag） */
  mode?: 'rag' | 'graphrag' | 'wiki'
  /** KB-11（M35/D2）：检索能力开关（解除 mode 互斥；两者皆空由后端按 mode 派生） */
  kb_vector?: boolean
  kb_graph?: boolean
  /** @deprecated 后端已移除该字段，仅新建表单兼容保留 */
  store_backend?: 'qdrant' | 'sqlite'
  top_k: number
  min_score: number
  /** M16/REQ-129①：库级 KG 抽取模型连接（空 = 默认 chat）与提示词覆写 */
  kg_conn_id?: string
  kg_prompt?: string
  /** M36/KB-6③：本体约束抽取挂载（本体侧只读词表注入 prompt 白名单；空 = 自由抽取） */
  kg_ontology_id?: string
  /** M36/KB-6①：库级抽取语料预算 chunks（0 = 默认 200） */
  kg_max_chunks?: number
  doc_count?: number
  chunk_count?: number
  created_at: string
  updated_at: string
}

/** graphrag 文档索引后的 KG 抽取结果（M14 ②⑥ 建制；D-O15 起自研抽取，degraded = 非阻断降级） */
export interface KBGraphragInfo {
  ok?: boolean
  method?: 'llm' | 'lightweight'
  chunks?: number
  entities?: number
  relationships?: number
  degraded?: boolean
  error?: string
  warnings?: string[]
}

export interface KBDoc {
  id: string
  kb_id: string
  title: string
  chunk_count?: number
  /** 向量维度（REQ-439/REQ-54；wiki 库零 embedding 为 0 如实零维） */
  dim?: number
  status: 'pending' | 'indexing' | 'success' | 'failed'
  error?: string
  graphrag?: KBGraphragInfo
  created_at: string
  updated_at?: string
}

/** 检索试运行命中（§6.9 retrieval 事件 hits 结构；B1 起附命中区间高亮） */
export interface KBHit {
  doc: string
  /** REQ-523/M330：溯源最后一跳——命中可下钻原文（graphrag 实体/claims 无文档为空） */
  doc_id?: string
  seq: number
  score: number
  excerpt: string
  strategy?: string
  /** B1 引用溯源：excerpt 内命中区间（rune 偏移，start 含 / end 不含） */
  spans?: { start: number; end: number }[]
  /** REQ-246：wiki 臂命中页溯源（chunk_id 解析为 doc 标题 + 序号，回答可下钻原文；非 wiki 臂为空） */
  sources?: { doc?: string; doc_id?: string; seq: number }[]
}

/** REQ-388/M387：C4 运行质量评估（Judge 三值；评估时点末轮 goal/answer 快照+工具轨迹） */
export interface RunEvaluationDTO {
  id: string
  run_id: string
  conversation_id: string
  goal: string
  answer: string
  score: number
  verdict: 'pass' | 'partial' | 'fail'
  reason: string
  tools: string[]
  created_at: string
}

/** REQ-524/M331：学习自测出题（概念子图——answer 作答后才展示） */
export interface QuizItem {
  id: string
  ontology_id: string
  concept_names: string[]
  question: string
  answer: string
  difficulty: string
  /** REQ-545/M352：出题预检裁决（''=未预检 | answerable | not_answerable） */
  coverage_verdict?: string
  /** REQ-572/M380：题型（short_answer 简答=主观 LLM 批改 | choice 单选 | judge 判断=客观确定性判定） */
  question_type?: string
  /** REQ-572/M380：客观题选项（作答前可见；正确答案存 answer 作答后揭示） */
  options?: string[]
}

/** REQ-246（M70）：wiki 页面（LLM 摄取生成的互链 Markdown 页面层） */
export interface WikiPage {
  id: string
  kb_id: string
  page_type: 'summary' | 'entity' | 'concept' | 'topic' | 'synthesis' | 'index'
  title: string
  content_md: string
  /** 溯源 chunk_id 数组（页 → chunk 池下钻原文） */
  sources: string[]
  created_at: string
  updated_at: string
}

/** REQ-246：wiki 重建结果（成本可见：实际 LLM 调用次数 / 未变更跳过数） */
export interface WikiBuildResult {
  ok: boolean
  pages: number
  llm_calls: number
  skipped_docs: number
  degraded?: boolean
  error?: string
  warnings?: string[]
  duration_ms: number
}

/** 检索响应（M14 ③④：mode = 实际生效的检索路径；degraded = KG 无命中/异常回退向量） */
export interface KBSearchResult {
  kb_id: string
  mode?: 'rag' | 'graphrag' | 'wiki'
  degraded?: boolean
  error?: string
  hits: KBHit[]
}

// ---- O13 由知识库构建本体（REQ-108，04 §3.7；主平台 4 端点） ----

/** KB 选择器条目（GET /api/kbs/selectable-for-ontology-build） */
export interface OntoBuildSelectableKB {
  id: string
  name: string
  description?: string
  mode?: 'rag' | 'graphrag'
  doc_count: number
  chunk_count: number
  kg_entities: number
  kg_relationships: number
  kg_ready: boolean
  updated_at?: string
}

/** 生成侧结构校验报告（入库时构建平面 PUT spec 做权威校验） */
export interface OntoBuildSpecReport {
  ok: boolean
  errors: ValidationError[]
  warnings?: string[]
}

/** 构建平面统一质量快评（REQ-267/M76：qualitygate 统一口径 save=false 零副作用）；degraded=构建平面不可达，仅本地结构校验兜底 */
export interface BuildQualitySummary {
  overall: number
  error_count: number
  warning_count: number
  degraded?: boolean
}

/** build-from-kb 结果（spec_json 为构建平面 Spec 同形草稿；cqs = REQ-90 能力问题） */
export interface OntoBuildResult {
  kb_id: string
  kb_name: string
  strategy: 'chunk-llm' | 'kg-direct' | 'hybrid'
  method?: string
  cq_mode: 'auto' | 'custom' | 'skip'
  cqs?: string[]
  rounds: number
  chunks_used: number
  truncated?: boolean
  spec_json: Spec
  validation_report: OntoBuildSpecReport
  quality?: BuildQualitySummary
  warnings?: string[]
}

/** chunks-to-kg 结果（D-O15：POST /api/kg/{id}/rebuild 显式重建自存 KG；graphrag 复用 M14 GraphragInfo） */
export interface ChunksToKGResult {
  kb_id: string
  chunks: number
  graphrag: KBGraphragInfo
}

/** kg-to-spec-json 结果（策略 B 独立入口：KG 薄映射；定位=编程接口无 UI 面，REQ-267③ 收口） */
export interface KGToSpecResult {
  kb_id: string
  method?: string
  kg_entities: number
  kg_relationships: number
  spec_json: Spec
  validation_report: OntoBuildSpecReport
  quality?: BuildQualitySummary
}

// ---- M7 技能（02 文档 §5.2 skill DDL / §6.12） ----

export interface SkillResource {
  name: string
  content: string
}

export interface Skill {
  id: string
  name: string
  description: string
  instruction: string
  tools: string[]
  resources: SkillResource[]
  /** REQ-373：''=普通技能 | 'collection'=技能集合（一卡多子技能，挂载按成员展开注入） */
  kind: string
  children: string[]
  builtin: boolean
  enabled: boolean
  created_at: string
  updated_at: string
}

/** REQ-371：目录式技能包导入报告（同名跳过不覆盖；failed 为解析/落库失败明细） */
export interface SkillImportReport {
  created: number
  names?: string[]
  skipped?: { name: string; reason: string }[]
  failed?: { name: string; reason: string }[]
  notes?: { skill: string; notes: string[] }[]
  lists_shrunk?: boolean
  /** REQ-373：按包归集结果（collection_name 非空且存在新建件时返回） */
  collection?: { name: string; members: number }
}

// ---- M5 工具注册表（02 文档 §6.8：id/name/desc，前端勾选落 agent.tools） ----

export interface ToolInfo {
  id: string
  name: string
  description: string
  source?: string
  /** REQ-451：能力分组标签（如「平台知识」，工具选择下拉徽标） */
  group?: string
}

// ---- M8 本体对接（构建平面 :8091 / 运行平面 :8090，同源反代；契约以本体平面源码为准） ----

/** 本体元数据（GET /api/ontologies 为裸数组；无 status/progress，前端按阶段派生） */
/** REQ-262/M256：跨本体引用登记一条（external_refs 单源；to_onto_id 空=外部词表/IRI 登记态）。 */
export interface ExternalRef {
  ref_id: string
  from_onto_id: string
  from_concept: string
  to_onto_id: string
  to_concept: string
  ref_kind: 'import' | 'alignment' | 'reuse'
  predicate?: string
  confidence?: number
  justification?: string
  created_by?: string
  created_at?: string
  note?: string
  dangling?: string
}

export interface Ontology {
  id: string
  name: string
  description?: string
  version?: number
  forked_from?: string | null
  created_at?: string
  updated_at?: string
  n_concepts?: number
  n_relations?: number
  n_instances?: number
  /** REQ-239/M65：版本发布状态机——draft（默认）| published（命名快照终态） */
  status?: 'draft' | 'published'
  version_name?: string
}

/** REQ-233②/M60：本体「被引用」三源聚合（GET /api/ontologies/{id}/references，主后端拼装） */
export interface OntologyPlanRef {
  id: string
  name: string
  engine?: string
  status: string
}
export interface OntologyReferences {
  ontology_id: string
  runtime_plans: OntologyPlanRef[]
  kb_vocabs: { id: string; name: string; mode?: string }[]
  companion_agents: { id: string; name: string }[]
  warnings?: string[]
}

/** REQ-376①/M172：匿名限制公理（后端模型/TTL/校验既有；REQ-472/M272 前端类型补齐承载编辑面） */
export interface SpecRestriction {
  type: 'some_values_from' | 'all_values_from' | 'cardinality' | 'min_cardinality' | 'max_cardinality'
  /** 对象属性名（引用 relations.name） */
  property: string
  /** some/all_values_from 值域概念名 */
  target?: string
  /** 基数（基数型） */
  value?: number
}

/** Spec 概念（S2 编辑对象） */
export interface SpecConcept {
  name: string
  label?: string
  definition?: string
  /** REQ-510/M318：建模备注（skos:note 导出） */
  note?: string
  parents?: string[]
  /** REQ-419/M215：同义词（TBox 一等公民——SKOS altLabel 导入捕获回写/手动编辑；check_answerable 命中面） */
  synonyms?: string[]
  /** REQ-472/M272：限制公理（后端 REQ-376① 既有承载——前端补类型开放编辑） */
  restrictions?: SpecRestriction[]
}

/** Spec 关系（有向 from → to）；evidence 证据分级（REQ-295①，declared>name>values，67 号 A2） */
export interface SpecRelation {
  name: string
  label?: string
  definition?: string
  from: string
  to: string
  evidence?: string
  /** REQ-473/M273：对象属性特性（transitive/symmetric/functional/inverse_functional；TTL 导出附加 rdf:type 行） */
  characteristics?: string[]
  /** REQ-473/M273：逆属性（引用 relations.name；TTL 导出 owl:inverseOf） */
  inverse_of?: string
  /** REQ-510/M318：建模备注（skos:note 导出） */
  note?: string
}

/** Spec 实例关系 */
export interface SpecInstanceRelation {
  rel: string
  target: string
}

/** Spec 实例 */
export interface SpecInstance {
  name: string
  concept: string
  attributes?: Record<string, unknown>
  relations?: SpecInstanceRelation[]
}

/** 本体 Spec（GET/PUT /api/ontologies/{id}/spec；PUT 全量、校验门控、递增 version） */
/** 数据属性声明（REQ-268/M77 表达力升级一期；与实例 attributes 键同名关联，TTL 导出 attr: 命名空间） */
export interface SpecDataProperty {
  name: string
  label?: string
  definition?: string
  /** 定义域概念名（可空=不限） */
  domain?: string
  /** 数据类型短名 string|number|integer|boolean|date（未知形态保留 IRI，空=string） */
  range?: string
}

/** REQ-269/M78：公理保留层（disjoint_with/equivalent_class；导入保真承载，TTL 同 IRI 回写） */
export interface SpecAxiom {
  type: 'disjoint_with' | 'equivalent_class'
  subject: string
  targets: string[]
}

export interface Spec {
  name: string
  description?: string
  concepts: SpecConcept[]
  relations: SpecRelation[]
  /** 数据属性声明层（REQ-268/M77；可选，存量资产零迁移） */
  data_properties?: SpecDataProperty[]
  axioms?: SpecAxiom[] // REQ-269/M78：可选公理保留层
  instances: SpecInstance[]
  /** REQ-248/G2：能力问题（仅 spec 层，不入 TTL/校验） */
  cq?: string[]
  /** REQ-544/M351 决策层（spec 层 v1 不入 TTL——判断的结构化资产；与 pkgspec.Decision 同名透传） */
  decisions?: { id: string; decision_question: string; required_slots?: { slot: string; source: string; missing_action?: string }[]; reject_routes?: { route: string; reason: string }[]; proof_scope?: string }[]
}

/** 校验错误（PUT spec 400 / POST validate） */
export interface ValidationError {
  path: string
  message: string
}

/** 构建产物元数据（GET /api/ontologies/{id}/artifacts） */
export interface ArtifactMeta {
  format: string
  size: number
  is_normalized?: boolean
  imported_at?: string
}

/** REQ-648/M456：批量导入回执（依赖解析三分：绑定/外部/失败） */
export interface ImportBatchBinding {
  from_id: string
  from_name?: string
  iri: string
  to_id?: string
  to_name?: string
  resolved: boolean
}
export interface ImportBatchItem {
  file: string
  ontology_id?: string
  name?: string
  ontology_iri?: string
  external_imports?: string[]
  lossy?: boolean
  warnings?: string[]
  error?: string
}
export interface ImportBatchResult {
  created: number
  failed: number
  items: ImportBatchItem[]
  bindings: ImportBatchBinding[]
  bound: number
}
/** 导入报告（POST /api/ontologies/import） */
export interface ImportReport {
  format: string
  lossy: boolean
  warnings: string[]
  lossy_note?: string
  unprojected?: string[]
  /** REQ-328/B：导入对账块——恒等式 triples_in = vocabulary + projected + remainder（unaccounted=0） */
  reconciliation?: {
    triples_in: number
    vocabulary: number
    projected: number
    remainder: number
    unaccounted: number
    inferred_notes?: string[]
    capture_rate?: number
  }
}

/** AI 草案结果（POST /api/ontologies/ai-draft） */
export interface ExtractedCQ { cq: string; origin?: string }
/** REQ-548/M355 工程领域容器（REQ-636-0ed0 起 workspace 更名 engineering；wire 键随 REQ-638-cf06 T3 切换） */
export interface Engineering {
  id: string
  name: string
  description: string
  default_kb_id: string
  default_profile_id: string
  default_agent_id: string
  /** REQ-661-4ae7：可选「默认团队」（指向一个项目）——建任务未填工作目录时预填其绑定目录；编排器清单把它和成员置顶 */
  default_project_id?: string
  created_at: string
  updated_at: string
  /** REQ-636-0ed0/M444-0ed0 任务计数尾列（顶层任务口径；树徽标「N 进行中 · M 等你」与侧栏等你总数数据源） */
  task_active_count?: number
  task_waiting_count?: number
  /** 过渡计数键（前端 T3 已不消费，REQ-641 随后端过渡列一并摘除） */
  project_count?: number
  conv_count?: number
}

// ---- REQ-637-6740/M445-6740 任务实体与 REQ-638-cf06/M446-cf06 任务板前端 ----

export type TaskStatus = 'todo' | 'in_progress' | 'waiting' | 'done' | 'cancelled'
export type TaskWaitingKind = '' | 'question' | 'approval' | 'decision' | 'deliverable' | 'failed'

/** 任务（一件事；124 号 §4.1） */
export interface Task {
  id: string
  engineering_id: string
  title: string
  description: string
  acceptance: string[]
  status: TaskStatus
  waiting_kind: TaskWaitingKind
  assignee_type: 'agent' | 'project'
  assignee_id: string
  confirm_mode: 'manual' | 'auto'
  work_dir: string
  conversation_id: string
  deliverable?: TaskDeliverable
  wake_count: number
  /** 分层任务（REQ-642-c3b2/M450-c3b2，124 号 §4.8）：父任务 id（空=顶层）/所属阶段号 */
  parent_id?: string
  stage_no: number
  kind?: string
  plan?: StagePlan
  /** 任务级手动指定的工作流技能（REQ-643-034b T8；空=编排器按技能描述自行匹配） */
  skill_id?: string
  position: number
  created_at: string
  updated_at: string
  done_at?: string
  cancelled_at?: string
}

/** 分层路线图（编排器结构化输出，task.plan）：阶段名＋门＋（轮到时填实的）子任务清单 */
export interface StagePlan {
  complexity: string
  split: boolean
  skill_id?: string
  stages: StageGate[]
}
export interface StageGate {
  name: string
  gate: 'confirm' | 'auto'
  subtasks?: StageSubtaskSpec[]
}
export interface StageSubtaskSpec {
  title: string
  kind?: string
  assignee_type?: string
  assignee_id?: string
  goal: string
  acceptance: string[]
  parallel?: boolean
  /** REQ-654-e9bf 任务依赖调度（场景方案 §5.1）：节点标识、依赖与落实回写（存量计划无这些字段，标识按缺省取） */
  id?: string
  depends_on?: string[]
  task_id?: string
  launched?: boolean
  skipped?: boolean
}

/** 计划节点状态视图（GET /api/tasks/{id}/children 的 nodes；REQ-654-e9bf）——未落实/受阻/已跳过的节点也在 */
export interface PlanNodeView {
  id: string
  stage_no: number
  index: number
  title: string
  depends_on?: string[]
  task_id?: string
  launched?: boolean
  /** pending=未落实；blocked=受阻（依赖已取消/被跳过）；其余沿任务行状态 todo/in_progress/waiting/done/cancelled；skipped=已跳过 */
  state: string
  /** 未落实节点此刻是否就绪 */
  ready?: boolean
  blocked_reason?: string
  waiting_reason?: string
  skipped?: boolean
  deps?: { id: string; title: string; state: string; done: boolean }[]
  /** 生效上游（显式依赖；没写依赖=上一阶段全部节点） */
  upstream?: string[]
  task?: Task
}

/** 子任务按阶段分组（GET /api/tasks/{id}/children，T7 阶段视图数据面） */
export interface TaskStageGroup {
  stage_no: number
  gate?: string
  name?: string
  tasks: Task[]
  /** REQ-654-e9bf：该阶段全部计划节点（含未落实、受阻、已跳过） */
  nodes?: PlanNodeView[]
}

/** 任务详情里子任务的生效上游行（上下文回执；REQ-655-8c1b） */
export interface TaskUpstreamRef {
  node_id: string
  title: string
  state: string
  task_id?: string
}

/** 过程视图的阶段行（REQ-657-2230） */
export interface ProcessStage {
  stage_no: number
  name: string
  gate: string
}

/** 过程视图节点表的一行（REQ-657-2230）：计划节点＋任务行状态＋负责人＋起止时间（取自任务状态记录）＋运行情况。
 *  编排器（父任务自身的会话）的 id 固定为 __parent */
export interface ProcessNode {
  id: string
  stage_no: number
  index: number
  title: string
  state: string
  depends_on?: string[]
  blocked_reason?: string
  waiting_reason?: string
  assignee_type?: string
  assignee_id?: string
  /** 负责人现名（REQ-671 二迭代——过程视图/导出文件人可读；实体已删省略，前端回落 id） */
  assignee_name?: string
  task_id?: string
  /** 首次进入进行中（没有则取最早的状态记录） */
  started_at?: string
  /** 进入终态（完成／取消）的时间；未了结省略 */
  ended_at?: string
  /** 进行中累计时长（仍在进行中的区间计到查询时刻） */
  active_ms: number
  run_count?: number
  total_tokens?: number
  event_count?: number
}

/** 全家聚合指标（REQ-657-2230）：单 run 过程账本的字段＋运行数、首末事件跨度、逐节点耗时 */
export interface ProcessMetrics {
  run_id?: string
  conversation_id?: string
  event_count: number
  participation?: { agent: string; total_tokens: number; tool_calls: number; duration_ms: number }[]
  interventions: {
    approval_requests: number
    approval_granted: number
    approval_denied: number
    interrupted_by_kind?: Record<string, number>
    steer_pushed: number
    hook_denied: number
    run_preempted: number
    delegate_phases?: Record<string, number>
    delegate_success_rate?: number
  }
  phases: {
    elapsed_ms: number
    workflow_nodes?: { name: string; duration_ms: number; open?: boolean }[]
  }
  run_count: number
  span_ms: number
  started_at?: string
  ended_at?: string
  node_spans?: { name: string; duration_ms: number; open?: boolean }[]
}

/** 父任务级过程视图（GET /api/tasks/{id}/process，REQ-657-2230） */
export interface TaskProcess {
  task_id: string
  title: string
  status: TaskStatus
  waiting_kind: string
  stages: ProcessStage[]
  nodes: ProcessNode[]
  /** 编排器（父任务自身的会话）——没有绑定会话时省略 */
  orchestrator?: ProcessNode
  /** 全家没有落库事件时省略 */
  metrics?: ProcessMetrics
  event_count: number
  key_event_count: number
  /** 父任务到整体确认或全部节点终态后才可导出 */
  exportable: boolean
  export_blocked_reason?: string
}

/** 合并事件一页（GET /api/tasks/{id}/process/events，REQ-657-2230） */
export interface ProcessEventPage {
  items: RunEventDTO[]
  total: number
  offset: number
  limit: number
}

/** 回放文件 task_meta 里的负责人注册表行（来源环境的 id→名记忆快照，REQ-671-220a） */
export interface ReplayAssigneeRef {
  assignee_type: 'agent' | 'project'
  assignee_id: string
  /** 来源环境实体名；实体已删除时回落为 id */
  name: string
  /** true=父任务自身的负责人（其余为计划节点负责人） */
  parent?: boolean
}

/** 回放文件 task_meta 段（REQ-671-220a 导出侧）——「存为本地任务」的预填面；旧版文件没有此段 */
export interface ReplayTaskMeta {
  title?: string
  description?: string
  acceptance?: string[]
  work_dir?: string
  skill_id?: string
  /** 技能名（来源环境）——同名重映射键 */
  skill_name?: string
  parent_assignee?: { assignee_type: 'agent' | 'project'; assignee_id: string }
  assignees?: ReplayAssigneeRef[]
}

/** 沉淀出的工作流技能草稿（POST /api/tasks/{id}/distill，T8——入库走 POST /api/skills 由用户确认） */
export interface SkillDraft {
  name: string
  description: string
  instruction: string
}

/** 交付卡（REQ-639-9ff3/M447-9ff3，124 号 §4.4）：task.deliverable 单槽=最近一次 */
export interface TaskDeliverable {
  run_id: string
  summary: string
  artifacts: { file_id?: string; name: string; path?: string }[]
  unfinished: string[]
  unverified: string[]
  structured: boolean
  mark?: 'verify_failed' | 'max_iterations'
}

/** 任务详情（GET /api/tasks/{id}）：任务字段＋绑定会话＋上下文回执 */
export interface TaskDetailResp extends Task {
  conversation: Conversation | null
  /** REQ-654-e9bf：子任务在其父计划里的节点视图（依赖与完成情况）；顶层任务省略 */
  node?: PlanNodeView | null
  context: {
    engineering: Engineering | null
    memory_scope: string
    work_dir: string
    work_dir_effective: string
    /** REQ-655-8c1b：本任务生效上游的落实情况 */
    upstream?: TaskUpstreamRef[]
  }
}

/** 任务评论 / 状态记录 / 时间线条目 */
export interface TaskComment {
  id: string
  task_id: string
  content: string
  run_id?: string
  created_at: string
}
export interface TaskStatusLog {
  id: string
  task_id: string
  from_status: string
  to_status: string
  waiting_kind: TaskWaitingKind
  reason: string
  run_id?: string
  actor: string
  created_at: string
}
export interface TaskTimelineItem {
  kind: 'status' | 'comment' | 'run' | 'deliverable'
  id: string
  created_at: string
  run_id?: string
  status?: TaskStatusLog
  comment?: TaskComment
  /** 运行卡（REQ-639：run.started→终态聚合；REQ-640：members=团队委派链成员分工） */
  run?: {
    started_at: string
    finished_at?: string
    reason?: string
    elapsed_ms?: number
    total_tokens?: number
    members?: { agent: string; total_tokens: number }[]
  }
  deliverable?: TaskDeliverable
}

/** REQ-551/M358 工作区记忆（Q-23 衍生②转正载体——候选/已入/已否三态，行级溯源可审计） */
export interface MemoryRec {
  id: string
  engineering_id: string
  content: string
  source_conversation_id: string
  source_message_id: string
  status: 'candidate' | 'accepted' | 'rejected'
  created_at: string
  updated_at: string
}

/** REQ-495/M304 笔记本（自产成果文档资产层；engineering_id 绑定工程实体一对多；wire 键随 T3 切换） */
export interface Notebook {
  id: string
  name: string
  description: string
  engineering_id?: string
  created_at: string
  updated_at: string
}
/** 笔记本页面（两级树第二级；source=manual|local|git，触碰同步=mtime 基线） */
export interface NotePage {
  id: string
  notebook_id: string
  title: string
  content_md: string
  source: string
  source_ref: string
  source_mtime: string
  position: number
  created_at: string
  updated_at: string
}

/** REQ-508/M316 概念停车场候选（材料→AI 铺清单；origin=材料原句引用，仅停车场呈现面不入 spec——概念级备注留痕归 REQ-510） */
export interface ConceptCandidate {
  name: string
  label?: string
  definition?: string
  origin?: string
}
export interface AiDraftJobState {
  id: string
  status: 'running' | 'done' | 'failed'
  progress?: string
  result?: AiDraftResult
  cqs?: ExtractedCQ[]
  dedup?: number
  /** REQ-508：概念停车场铺候选结果（ai-concept-park） */
  concepts?: ConceptCandidate[]
  topic?: string
  truncated?: number
  /** REQ-595/M406：由数据源构建提案（datasource/analyze；轮询同通道透出） */
  datasource?: DataSourceProposal
  error?: string
}
/** REQ-595/M406 由数据源构建——列画像（采样面透出；is_unique=采样内口径如实标注） */
export interface DataSourceColumnProfile {
  column: string
  decl_type: string
  sampled_rows: number
  null_count: number
  is_unique: boolean
  top_values?: { value: string; count: number }[]
  enum_candidates?: string[]
  date_formats?: string[]
}
export interface DataSourceTableProfile {
  table: string
  sampled_rows: number
  columns?: DataSourceColumnProfile[]
  error?: string
}
/** LLM 隐含外键建议（必人审——勾选采纳后前端才并入 spec，不静默落库） */
export interface DataSourceFKSuggestion {
  table: string
  column: string
  target_table: string
  reason?: string
}
/** REQ-595 分析提案（spec=确定性骨架；FK 建议不含在 spec 内） */
export interface DataSourceProposal {
  name: string
  spec: Spec
  tables: DataSourceTableProfile[]
  fk_suggestions?: DataSourceFKSuggestion[]
  warnings?: string[]
  llm_used: boolean
  llm_skipped?: string
  llm_fallback?: boolean
}
/** 质量门禁报告（REQ-312/M116：完整 Report 透出——三维分+Findings+Stats，qualitygate 同形） */
export interface QualityFinding {
  severity: 'error' | 'warning' | 'info'
  dimension?: string
  message: string
  samples?: string[]
}
export interface QualityScore {
  overall: number
  completeness: number
  consistency: number
  maintainability: number
}
export interface QualityReport {
  pass?: boolean
  strict?: boolean
  error_count: number
  warning_count: number
  info_count?: number
  findings?: QualityFinding[]
  score?: QualityScore
  stats?: { concepts: number; relations: number; instances: number; data_properties?: number; axioms?: number }
}

/** REQ-346/M146：CQ 基准集「测我」单次运行报告（runs 追加式历史；三率+逐条信号） */
export interface CqBenchmarkRun {
  ontology_id: string
  version: number
  dataset: string
  ts: string
  signals: { id: string; cq: string; kind?: string; difficulty?: string; translated: boolean; whitelist_ok: boolean; gold_aligned: boolean; query?: string; error?: string }[]
  translated: number
  whitelist: number
  gold_aligned: number
  total: number
  note?: string
  /** REQ-367/M165：双维分层跑分（difficulty/kind 各档独立三率） */
  by_difficulty?: Record<string, { total: number; translated: number; whitelist: number; gold_aligned: number }>
  by_kind?: Record<string, { total: number; translated: number; whitelist: number; gold_aligned: number }>
  /** REQ-352/M152：口径声明（判定口径/分层口径/数据集版本/评测器版本）——版本对比视图消费防口径漂移误读 */
  metric_definition?: { translated?: string; whitelist?: string; gold_aligned?: string; stratified?: string; dataset_rev?: string; generator_ver?: string }
}

/** REQ-331/M131：资产级质量评分历史行（source=draft|ingest|manual；趋势线+三点对照取数源） */
export interface QualityScoreRow {
  id: number
  ontology_id: string
  version: number
  source: 'draft' | 'ingest' | 'manual'
  overall: number
  completeness: number
  consistency: number
  maintainability: number
  error_count: number
  warning_count: number
  created_at: string
}

export interface AiDraftResult {
  spec: Spec
  rounds: number
  warning?: string
  /** REQ-247/G4 + REQ-312/M116：草案质量报告（完整 qualitygate.Report） */
  quality?: QualityReport
}

// ---- OntoChat 多轮引导（REQ-103 模式 A）----

/** 会话阶段：cq 列 CQ → domain 逐轮补全 → draft/refine 草稿与修正 → done 已入库 */
export type OntoChatStage = 'story' | 'cq' | 'domain' | 'draft' | 'refine' | 'done'

export interface OntoChatMessage {
  role: 'user' | 'assistant' | 'system'
  content: string
  ts: string
}

export interface OntoChatContext {
  description: string
  cqs?: string[]
  hints?: string[]
  draft_spec?: unknown
  story_step?: number // REQ-275：访谈当前步（0 起）
  story_answers?: string[]
  draft_story?: string // REQ-275：用户故事（访谈制品）
  test_report?: { // REQ-342/OC-2：会话草稿覆盖测试报告（test 站）
    verdicts: { cq: string; verdict: string; explanation?: string }[]
    passed: number
    total: number
    pass_rate: number
  }
}

export interface OntoChatSession {
  id: string
  title: string
  stage: OntoChatStage
  round: number
  messages?: OntoChatMessage[]
  context?: OntoChatContext
  ontology_id?: string
  /** REQ-354/P2·G4 归属审计两列（REQ-360 D 产出清单消费：agent_id 过滤+来源徽标） */
  source?: 'page' | 'agent_chat'
  agent_id?: string
  created_at: string
  updated_at: string
}

/** REQ-338③：OntoChat 草稿版本链快照（draft/refine 每次生成落全量快照；confirm=增量确认调整后的入库形态）。 */
export interface OntoChatDraftVersion {
  version: number
  source: 'draft' | 'refine' | 'confirm'
  round: number
  materials?: string[]
  spec_json: Spec
  created_at: string
}

/** turn 响应：reply 为 assistant 回复；draft 仅生成轮产出 */
export interface OntoChatTurnResult {
  reply: string
  stage: OntoChatStage
  round: number
  draft?: Spec
  warning?: string
  quality?: QualityReport
  session: OntoChatSession
}

/** REQ-271/M80：生成轮异步 job（202 返回 job_id；GET /api/ontochat/jobs/{id} 轮询终态） */
export interface OntoChatJob {
  id: string
  session_id: string
  status: 'queued' | 'running' | 'done' | 'error' | 'cancelled'
  error?: string
  progress?: string
  result?: {
    reply?: string
    stage?: OntoChatStage
    round?: number
    warning?: string
    quality?: QualityReport
    draft?: Spec
    session?: OntoChatSession
    cqs?: OntoChatExtractedCQ[] // REQ-272：CQ 抽取 job 终态候选
    duplicate_count?: number
    clusters?: OntoChatCluster[] // REQ-273：CQ 分析 job 终态簇
    dedup_count?: number
    merged_groups?: { keep: string; duplicates: string[] }[] // REQ-342/OC-3：paraphrase 去重明细
    dedup_skipped?: boolean // REQ-342/OC-3：去重步降级（只聚类未去重）
    purification?: { compound_found: number; split_out: number; named_found: number; abstracted: number } // REQ-342/OC-1：净化统计
    purification_degraded?: boolean // REQ-342/OC-1：净化轮降级（用抽取原清单）
    verdicts?: OntoChatCQVerdict[] // REQ-274：覆盖测试判定（Yes/No/Unknown）
    passed?: number
    total?: number
    pass_rate?: number
  }
  created_at: string
  updated_at: string
}

/** REQ-272：单条 CQ 抽取候选（origin=抽取|拆分|抽象，两净化算子标注） */
export interface OntoChatExtractedCQ {
  cq: string
  origin?: string
}

/** REQ-274：单条 CQ 覆盖判定（Unknown=单条调用失败如实标注，不静默放行） */
export interface OntoChatCQVerdict {
  cq: string
  verdict: 'Yes' | 'No' | 'Unknown'
  explanation?: string
}

/** REQ-273：CQ 主题簇（去重+聚类结果，人工确认后应用写回） */
export interface OntoChatCluster {
  label: string
  cqs: string[]
}

/** GET /api/ontochat/prompts：提示词只读清单（REQ-271⑥，页面显示=运行时注入同一份数据） */
export interface OntoChatPrompt {
  id: string
  label: string
  purpose: string
  source: string
  text: string
}

/** 注入指引（GET /api/ontologies/{id}/guide） */
export interface GuideResponse {
  ontology_id: string
  guide: string
}

/** 运行方案（运行平面 :8090；status 状态机 created→starting→running⇄stopped→error） */
export interface RuntimeProfile {
  id: string
  name: string
  engine?: string
  ontology_ids: string[]
  config?: Record<string, unknown>
  port?: number
  status: 'created' | 'starting' | 'running' | 'stopped' | 'error'
  pid?: number
  last_error?: string
  last_error_at?: string
  created_at?: string
  updated_at?: string
  /** REQ-234①/M61：装载质量快照 JSON {oid:{overall,error_count,warning_count}}（启动异步快评） */
  loaded_quality?: string
  /** REQ-239/M65：装载发布状态快照 JSON {oid:{status,version_name}}（draft 装载警示数据源） */
  loaded_status?: string
}

// ---- P1 尾适配（REQ-92/93/94 + 学习示例） ----

/**
 * 版本原始源文件格式（VersionMeta.original_format；REQ-93 源码视图按格式选渲染模式）。
 * 与构建平面 SaveVersion 落库口径一致：turtle / owl_rdfxml / spec_json / csv / graphml。
 */
export type OriginalFormat = 'turtle' | 'owl_rdfxml' | 'spec_json' | 'csv' | 'graphml'

/** 版本历史条目（GET /api/ontologies/{id}/versions，REQ-93） */
export interface VersionMeta {
  version: number
  created_at: string
  has_original: boolean
  original_format?: string
  original_size?: number
}

/** REQ-541：版本行并入发布快照 tag（version_name 发布命名随 release 透出） */
export interface VersionRow extends VersionMeta {
  release?: { version_name?: string; published_at?: string }
}

export interface VersionsResponse {
  ontology_id: string
  /** REQ-509/M317：实际返回 VersionRow（含 release.version_name）——保持字段兼容 */
  versions: VersionRow[] | null
}

/** 翻译透视条目（GET /api/runtime-profiles/{id}/trace，REQ-94；失败查询也留痕） */
export interface TraceEntry {
  id?: number
  ts: string
  tool: string
  profile_id: string
  ontology_id: string
  sparql: string
  took_ms: number
  result_count: number
  ok: boolean
  error?: string
  nl?: string // REQ-333：自然语言原问题（NL2SPARQL 翻译对照）
}

export interface TraceResponse {
  profile_id: string
  traces: TraceEntry[] | null
}

/** 内置学习示例（GET /api/ontologies/seed-learning） */
export interface LearningExample {
  key: string
  name: string
  description: string
}

// ---- KG 自存 + 消费/审计（D-O15/REQ-110：去-semantica 化，主平台自研 /api/kg、/api/audit）----

/** KG 实体（GET /api/kg/{kbID}；name 库内业务键，同 KB 跨 doc 同名归一） */
export interface KGEntity {
  id: string
  kb_id: string
  doc_id?: string
  name: string
  type?: string
  description?: string
  /** M36/KB-7②：人工别名（分号分隔；检索/搜索命中别名；重建保留） */
  alias?: string
  created_at?: string
}

/** KG 关系（source/target 引用实体 name；type 为大写短语，如 IS_A/具有/引发） */
export interface KGRelationship {
  id: string
  kb_id: string
  doc_id?: string
  source: string
  target: string
  type?: string
  created_at?: string
}

/** KG claim：实体的一条可溯源陈述（原文句），chunk_id 指向出处片段 */
export interface KGClaim {
  id: string
  kb_id: string
  doc_id?: string
  chunk_id?: string
  subject: string
  text: string
  created_at?: string
}

/** KG 子图读取结果（GET /api/kg/{kbID}；消费页图谱/审计页数据源） */
export interface KGReadResult {
  kb_id: string
  entities: KGEntity[]
  relationships: KGRelationship[]
  claims: KGClaim[]
  counts: { entities: number; relationships: number; claims: number }
}

/** 审计决策留痕（GET/POST /api/audit/decisions；derived_from 指向前置决策构成溯源链） */
export interface OntoDecision {
  id: string
  subject_kind: 'kg' | 'ontology' | 'kb' | 'manual'
  subject_id: string
  title: string
  rationale?: string
  derived_from?: string
  meta_json?: string
  created_at: string
}

/** 审计决策录入入参（POST /api/audit/decisions；id/subject_kind 缺省由后端补） */
export interface OntoDecisionInput {
  subject_kind?: OntoDecision['subject_kind']
  subject_id?: string
  title: string
  rationale?: string
  derived_from?: string
  meta_json?: string
}

// ---- P2 本体增量（REQ-95 版本 diff / REQ-96 CSV 灌装 / REQ-83 fork） ----

/** diff 字段级变化：from → to（REQ-95） */
export interface DiffFieldChange {
  from: unknown
  to: unknown
}

/** diff 变更条目：元素名 + 字段级变化集合 */
export interface DiffChanged {
  name: string
  fields: Record<string, DiffFieldChange>
}

/** diff 元素（三集合之一：概念 / 关系 / 实例，按 id=name 对齐） */
export type DiffItem = SpecConcept | SpecRelation | SpecInstance

/** diff 单集合（concepts / relations / instances 同构） */
export interface DiffCollection {
  added: DiffItem[]
  removed: DiffItem[]
  changed: DiffChanged[]
}

/** 引用影响统计：变更元素被 relations/instances 引用的次数 */
export interface DiffImpact {
  name: string
  referenced_by: number
}

/** 版本 diff（GET /api/ontologies/{id}/diff?from&to；400 版本无快照 / 404） */
export interface DiffResult {
  from_version: number
  to_version: number
  concepts: DiffCollection
  relations: DiffCollection
  instances: DiffCollection
  impact: DiffImpact[]
}

/** CSV 灌装统计（REQ-292/294/295 扩展：B6 归一命中数/B2 活动流判据/实际物化数） */
export interface CsvIngestStats {
  rows_read: number
  instances_generated: number
  skipped_empty_key: number
  case_insensitive_matches?: number
  activity_hint?: boolean
  instances_materialized?: number
}

/** 构建产出人话 note（REQ-295②，67 号 A3 四类：merged/unmatched/case/unlinked，带具体数字） */
export interface BuildNote {
  kind: string
  text: string
}

/** CSV 灌装预览（mode=preview）；base_version 供 apply 回传防陈旧（REQ-293②） */
export interface CsvIngestPreview {
  stats: CsvIngestStats
  warnings: string[] | null
  draft: SpecInstance[] | null
  notes?: BuildNote[] | null
  base_version?: number
}

/** CSV 灌装确认入库（mode=apply）；overlays_* = 重放后的人工编辑保留计数（REQ-292①） */
export interface CsvIngestApplyResult {
  saved: boolean
  version: number
  stats: CsvIngestStats
  warnings?: string[] | null
  notes?: BuildNote[] | null
  overlays_applied?: number
  overlays_skipped?: number
}

/** CSV 灌装映射配置（REQ-96 P2b；GET/PUT /api/ontologies/{id}/ingest-mapping） */
export interface IngestMapping {
  concept: string
  key_column: string
  relation_columns?: string[]
  attribute_columns?: string[]
  skip_rows?: number
  /** 列名 → 转换类型（int/number/date/bool；缺省 string 原样） */
  type_rules?: Record<string, string>
  /** 关系列多值分隔符（空 = 整格单值） */
  multi_value_sep?: string
}

/** fork 入参（POST /api/ontologies/{id}/fork；REQ-83） */
export interface ForkOntologyInput {
  name?: string
  description?: string
}

// ---------------------------------------------------------------------------
// 工具链配置（REQ-75/76，GET/POST /api/pipelines 等；04 §4.6）
// ---------------------------------------------------------------------------

/** 七阶段候选工具（tools.json 数据驱动，REQ-77 开放性） */
export interface PipelineStageTool {
  id: string
  stage: string
  name: string
  license?: string
  mode: 'builtin' | 'guided' | 'managed'
  eats?: string[]
  gives?: string[]
  guide?: { install?: string; handoff?: string; entry?: string }
  learning?: string
}

/** 单阶段选择（pipeline_profile.stages 的值） */
export interface PipelineStageSelection {
  tool: string
  mode: string
  params?: Record<string, unknown>
}

/** 工具链配置（pipeline_profile 行） */
export interface PipelineProfile {
  id: string
  name: string
  ontology_id?: string
  runtime_profile_id?: string
  stages: Record<string, PipelineStageSelection>
  checklist: Record<string, unknown>
  created_at?: string
  updated_at?: string
}

/** 引导清单条目（guided 阶段聚合；key = tool:<stage>:<tool_id>） */
export interface PipelineChecklistItem {
  key: string
  kind: 'tool' | 'task'
  stage: string
  title: string
  detail?: string
  entry_url?: string
}

/** catalog 响应（七阶段固定顺序 + 分组清单） */
export interface PipelineCatalogResponse {
  stages: string[]
  catalog: Record<string, PipelineStageTool[]>
}

/** 配置详情响应（profile + checklist 视图） */
export interface PipelineDetail {
  profile: PipelineProfile
  checklist: PipelineChecklistItem[]
}

/** REQ-226/M54：Agent 配置版本快照（保存即版本；一键回滚数据面） */
export interface AgentConfigVersion {
  id: string
  agent_id: string
  version: number
  config_json: string
  note: string
  created_at: string
}

// ---------------------------------------------------------------------------
// REQ-292/M96 对象级 overlay（编辑三层 base+overlay+audit；67 号 B4/B5）
// ---------------------------------------------------------------------------

/** REQ-278/M103 影响分析报告（GET /api/ontologies/{id}/impact） */
export interface ImpactItem {
  kind: string
  name: string
  action: string
  risk: 'high' | 'medium' | 'low'
  reasons?: string[]
}
export interface ImpactReport {
  changes: Record<string, { added?: string[]; removed?: string[]; changed?: string[] }>
  blast: ImpactItem[]
  implied: string[]
  summary: { high: number; medium: number; low: number }
}

/** REQ-542/M349 构建面只读闭包预览（GET /api/ontologies/{id}/closure-preview；三出料集合） */
export interface ClosureNode {
  onto_id: string
  name?: string
  resolution: 'root' | 'head' | 'pin' | 'missing'
  version: number
  concepts: number
  spec_sha256?: string
}
export interface ClosureEdge {
  from_onto_id: string
  to_onto_id: string
  ref_kind: 'import' | 'reuse'
  from_concept?: string
  to_concept?: string
  via_imports?: boolean
  dangling?: string
}
export interface ClosureSchemaSection {
  onto_id: string
  resolution: 'root' | 'head' | 'pin'
  version: number
  concepts: { name: string; label?: string; definition?: string; parents?: string[]; synonyms?: string[] }[]
  relations: { name: string; from: string; to: string; label?: string }[]
  data_properties?: { name: string; domain?: string; range?: string }[]
}
export interface ClosurePreview {
  root_id: string
  generated_at: string
  nodes: ClosureNode[]
  edges: ClosureEdge[]
  remote_skipped?: string[]
  dangling?: { onto_id: string; ref_id: string; code: string; detail: string }[]
  pins?: Record<string, number>
  pin_conflicts?: Record<string, string>
  schema: {
    sections: ClosureSchemaSection[]
    concept_names: string[]
    name_conflicts?: { name: string; onto_ids: string[] }[]
    total_concepts: number
  }
  cycles: string[][]
}

/** overlay 行（GET /api/ontologies/{id}/overlays；effective/missing 为服务端实时计算） */
export interface OverlayRow {
  ontology_id: string
  logical_id: string
  kind: 'concept' | 'relation' | 'data_property' | 'instance'
  name: string
  action: 'edit' | 'add' | 'delete'
  base_json: string
  overlay_json: string
  revision: number
  updated_at: string
  actor?: string
  effective?: boolean
  missing?: boolean
  kind_label?: string
}

// REQ-224 H10/60 号搭车件：本体消费贡献度量（onto_* facade 工具命中统计）
export interface OntoContributionTarget {
  target: string
  count: number
}
export interface OntoContribution {
  ontology_id: string
  total_hits: number
  ok_hits: number
  first_hit_at?: string
  last_hit_at?: string
  by_tool?: { tool: string; count: number }[]
  top_targets?: OntoContributionTarget[]
  recent?: { id: string; tool: string; target?: string; ok: boolean; created_at: string; run_id?: string; conversation_id?: string }[]
}
export interface OntoContributionSummaryRow {
  ontology_id: string
  total_hits: number
  ok_hits: number
  last_hit_at?: string
  last_tool?: string
}
/** REQ-482/M282④：组维度——一次回答（run）命中的本体集合与方案归因 */
export interface OntoRunGroup {
  run_id: string
  profile_id?: string
  hits: number
  last_hit_at?: string
  ontologies: string[]
}
// REQ-224①：会话状态机读模型与变更留痕
export interface ConversationStateSnapshot {
  conversation_id: string
  phase: 'waiting_approval' | 'waiting_human' | 'running' | 'scheduled' | 'idle'
  running: boolean
  interrupt_state?: Record<string, unknown>
  scheduled: boolean
  schedule?: { interval_minutes: number; max_runs: number; done: number } | null
  todo_present: boolean
  todo_head?: string
  context_state: boolean
  updated_at: string
}
export interface ConversationStateLogRow {
  id: string
  conversation_id: string
  field: 'interrupt_state' | 'context_state' | 'todo_json' | 'schedule'
  prev?: string
  next?: string
  reason?: string
  created_at: string
}

// REQ-208/M42 余项：可继续子 Agent（continuation）后台委派
export interface ConversationDelegate {
  id: string
  parent_conversation_id: string
  child_conversation_id: string
  member_agent_id: string
  member_name?: string
  task: string
  status: 'running' | 'completed' | 'failed' | 'stopped'
  run_id?: string
  steer_note?: string
  result_digest?: string
  error?: string
  created_at: string
  finished_at?: string
}
