// Package chat 负责 Agent 运行时装配与执行。
// 每次运行按当前配置装配（配置驱动，验收5），支持单 Agent 直聊与项目多 Agent 协作（M4）。
// M9：技能挂载生效（§6.12 注入）+ MCP servers 工具装载（§6.11，失败降级）。
package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cloudwego/eino/adk"
	einotool "github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"

	"github.com/ontoagents/ontoagents/backend/internal/fsutil"
	"github.com/ontoagents/ontoagents/backend/internal/inference"
	"github.com/ontoagents/ontoagents/backend/internal/ontology"
	"github.com/ontoagents/ontoagents/backend/internal/secrets"
	"github.com/ontoagents/ontoagents/backend/internal/skill"
	"github.com/ontoagents/ontoagents/backend/internal/store"
	"github.com/ontoagents/ontoagents/backend/internal/tool"
)

// mcpFetchTimeout 单个 MCP server 连接+列工具的超时（§13：不做重试风暴）。
const mcpFetchTimeout = 10 * time.Second

// Assembler 从平台配置装配 Eino Agent。
type Assembler struct {
	Store     *store.Store
	Box       *secrets.Box
	Tools     *tool.Registry
	Composer  *skill.Composer   // M9：技能注入（nil 时技能不生效）
	Ontology  *ontology.Service // M8：本体对接（nil 时本体不生效）
	FilesRoot string            // M11：项目文件根目录（空=save_file 不启用），如 ./data/projects
	// REQ-336：智能体默认文件根（如 <DB 同级>/agent-files）——未设置 work_dir 的智能体回落
	// AgentFilesRoot/{agent_id} 作为文件工具安全根与对话附加文件落位（空=维持旧行为返回空）。
	AgentFilesRoot string
	CheckPoints    CheckPoints // M11 收尾：中断检查点存储（nil=中断不持久化、无法恢复）
	// REQ-214/M46：连接器插件服务基址（如 http://127.0.0.1:8093）——kubernetes/ssh 连接器
	// 经此走标准 MCP 客户端管线；空 = 插件服务未启用（k8s/ssh 连接器装配降级告警）。
	PluginEndpoint string
	// REQ-208/M42 余项：可继续子 Agent 后台委派管理器（nil=不装配 delegate_* 工具族——
	// 单测/旧调用路径兼容；生产装配在 main.go，运行执行器与 A2A RunFunc 同管线）。
	Delegates *DelegateManager
	// REQ-426/M222：推理后端注册表（nil=CLI 外部成员不装配——旧构造路径兼容；
	// 生产装配在 main.go 与 chat.Service 共用同一 Registry 实例）。
	Inference *inference.Registry
	// REQ-427/M223：docker 可达探测（sandbox_mode=docker 的 CLI 成员三前置之沙箱执行世界；
	// nil=docker 视为不可用。生产装配在 main.go 从 runtime 后端注入，单测用桩注入）。
	DockerProbe func(ctx context.Context) bool
	// KBRetriever REQ-430/M226：知识库检索闭包（外部成员上下文供给源之二；nil=KB 源不参与。
	// 生产装配在 main.go 从 KBSource 适配器注入——经接口反转防包环，沿 REQ-355 R1 先例）。
	KBRetriever func(ctx context.Context, kb *store.KnowledgeBase, query string, topK int, minScore float64) (string, error)
	// OnPlanNodesAdded REQ-642-c3b2/M450-c3b2 T7／REQ-654-e9bf/M462-e9bf：分层编排器把子任务写入计划后的
	// 推进回调（api 接线：调度器按就绪集落实＋建绑定会话＋detached 启动；nil=只写计划不推进，单测兼容）。
	OnPlanNodesAdded func(taskID string)
}

// WorkflowMeta 工作流装配元数据（REQ-205/M40：workflow_mode 兑现——节点清单与模式，
// 消费侧 workflow.node 事件与前端进度高亮的数据源）。
type WorkflowMeta struct {
	Mode  string   `json:"mode"`  // sequential | parallel | loop
	Nodes []string `json:"nodes"` // 节点（成员）名清单，按项目成员序
}

// BuildResult 装配产物。
type BuildResult struct {
	Runner          *adk.Runner
	Agent           adk.Agent         // REQ-385/M181：裸 Agent（TurnLoop PrepareAgent 每轮取用；Runner 供旧路径直跑）
	AgentName       string            // 根 Agent 名
	ModelLabel      string            // 根 Agent 的连接名@模型名
	ConnID          string            // 根 Agent 使用的连接
	SourceOf        map[string]string // 工具 function name -> 来源（tool.call 事件 source 标注）
	Warnings        []string          // 装配期告警（并入 run.started data）
	LoadedSkills    []*store.Skill    // 本次运行生效的技能（skill.loaded 事件，M9）
	OntoUnavailable *ontology.Issue   // M8：本体挂载降级（ontology.unavailable 事件，§6.10-4）
	Snapshot        map[string]any    // REQ-117/M17 装配快照（mode + agents[]：模型/工具/技能/MCP/最终指令），调试模式随 run.started 透出
	MaxIteration    int               // REQ-311 A4：根 Agent 归一后的迭代上限（run.started max_iteration_effective——生效值可感知）
	// Workflow REQ-205/M40：工作流装配元数据（nil=非工作流；消费侧 workflow.node 事件与前端进度高亮数据源）
	Workflow *WorkflowMeta
	// TaskUpstream REQ-655-8c1b/M463-8c1b：本次运行注入简报的上游节点标题（run.started 事件数据
	// task_upstream——父任务级过程视图据此显示每个节点收到了什么；非子任务为空）
	TaskUpstream []string
}

// Runtime 兼容别名（历史调用方）。
type Runtime = BuildResult

// Assemble 按会话归属装配 Runner：agent 直聊单 Agent；项目会话按 collab_mode 装配多 Agent（§6.4）。
// assembleScope 装配期会话范围（M8 mount + M11 项目文件上下文）。
type assembleScope struct {
	Mount                string   // 本体运行方案 profile id（空=未挂载；REQ-619 起多选场景为 Mounts[0] 语义等价位——新代码请用 Mounts）
	Mounts               []string // 本体运行方案集合（REQ-619/M427 多选；单值存量经 MountsOf 回落装 入）
	ProjectID            string   // 项目文件目录归属（M11；空=agent 会话）
	ConversationID       string   // 产物归属会话
	SkillsDisabled       bool     // 会话级技能开关：enable_skills=false 时本次装配不注入技能
	ToolApprovalOverride string   // REQ-135②：对话级工具审批覆盖（''=跟随 Agent 级 | on | off）
	// ExtContext REQ-430/M226：外部成员委派上下文供给闭包（项目文件清单/知识库检索/本体概念
	// 三源打包；nil=会话无可用源）。连接器 context_injection=auto 时成员委派按任务惰性取用。
	ExtContext func(ctx context.Context, task string) string
	// Mentions REQ-623/M433：@ 点名目标（ctx 注入——handler 在 runCtx 上 WithMentionTargets；
	// mention 分散模式与既有模式 @ 直投增强共用；nil=无点名走原协作编排）。
	Mentions []MentionTarget
	// Task REQ-637-6740/M445：任务绑定会话的任务（nil=非任务会话）——系统提示词追加任务简报段
	// （标题/目标/验收标准＋交付块协议，124 号 §4.3）。
	Task *store.Task
	// TaskWorkDir 任务工作目录（REQ-637；仅智能体任务会话取值）——文件工具安全根首位优先
	// （resolveWorkRoot）；团队任务是项目会话，写项目绑定目录，任务目录对其不生效。
	TaskWorkDir string
	// Upstream REQ-655-8c1b/M463-8c1b：子任务生效上游里已完成节点的交付摘要（注入任务简报段；
	// 顶层任务或上游未完成为空）。UpstreamNodes 为注入的节点标题（run.started 留痕）。
	Upstream      []store.UpstreamItem
	UpstreamNodes []string
	// ToolNames REQ-665-47f0：装配面工具名→来源（assembleTools 后由装配路径回填）——基础
	// 提示词条件纪律段（todo_write/job_output 等）的依据；nil=按无条件句注入。
	ToolNames map[string]string
}

// resolveWorkRoot REQ-202 ①：文件原语工具的安全根解析——项目会话沿用项目文件根
// （ProjectDirRoot：绑定 local_dir 优先，回退 FilesRoot/{projectID}）；非项目会话用
// agent.work_dir（~ 展开 + IsAbsDir 校验，非法值告警返回空——不放松安全边界）；
// REQ-336：未设置 work_dir 时回落默认目录 AgentFilesRoot/{agent_id}（web=仓库 data/、
// 客户端=数据目录内，与 dir-files 视图/对话附加文件上传同一解析）。
// REQ-637-6740：任务绑定会话带任务工作目录时首位优先（任务目录是文件工具的授权根，信任级别
// 与项目绑定目录相同——不做白名单；审批档/审计/cmdGuard 照常生效，124 号 §8）。
func (a *Assembler) resolveWorkRoot(sc assembleScope, ag *store.Agent) string {
	if sc.TaskWorkDir != "" {
		return sc.TaskWorkDir
	}
	if sc.ProjectID != "" && a.FilesRoot != "" {
		if root, err := tool.ProjectDirRoot(tool.ProjectDirDeps{Store: a.Store, ProjectID: sc.ProjectID, FilesRoot: a.FilesRoot}); err == nil {
			return root
		}
	}
	if ag != nil {
		d := fsutil.NormalizeDir(ag.WorkDir)
		if d != "" && fsutil.IsAbsDir(d) {
			return d
		}
		if a.AgentFilesRoot != "" {
			d := filepath.Join(a.AgentFilesRoot, ag.ID)
			if err := os.MkdirAll(d, 0o755); err == nil && fsutil.IsAbsDir(d) {
				return fsutil.NormalizeDir(d)
			}
		}
	}
	return ""
}

func (a *Assembler) Assemble(ctx context.Context, agent *store.Agent, conv *store.Conversation) (*BuildResult, error) {
	if agent == nil {
		return nil, fmt.Errorf("agent is nil")
	}
	// M8：会话挂载的运行方案（O-6；REQ-619/M427 起多选 ids 优先、回落单值 legacy）+ M11 项目上下文
	sc := assembleScope{}
	if conv != nil {
		sc.Mounts = ontology.MountsOf(conv.RuntimeProfileIDs, conv.RuntimeProfileID, conv.OntologyEnabled)
		if len(sc.Mounts) > 0 {
			sc.Mount = sc.Mounts[0]
		}
		sc.ConversationID = conv.ID
		if conv.ProjectID != nil {
			sc.ProjectID = *conv.ProjectID
		}
		sc.ExtContext = a.buildExtContext(ctx, conv, sc.Mounts) // REQ-430/M226
		// 会话级技能开关（§6.12）：false 时本次装配剥离 Skills（单点生效，覆盖指令注入 + 工具白名单 + skill.loaded）
		if conv.EnableSkills != nil && !*conv.EnableSkills {
			sc.SkillsDisabled = true
		}
		if conv.ToolApproval != nil { // REQ-135②：对话级审批覆盖（合并顺序 = 对话级 > Agent 级）
			sc.ToolApprovalOverride = *conv.ToolApproval
		}
		// REQ-637-6740/M445：任务绑定会话——任务简报段＋任务工作目录（团队任务是项目会话，不取任务目录）
		if task := a.taskOf(conv); task != nil {
			sc.Task = task
			if conv.Scope != "project" {
				sc.TaskWorkDir = taskWorkDir(task.WorkDir)
			}
			// REQ-655-8c1b：子任务的上游交付摘要（显式依赖；没写依赖取上一阶段）
			if node, all, err := a.Store.TaskPlanNode(task); err == nil && node != nil {
				sc.Upstream = store.UpstreamDeliverables(all, node)
				for _, u := range sc.Upstream {
					sc.UpstreamNodes = append(sc.UpstreamNodes, u.Title)
				}
			}
		}
	}
	var res *BuildResult
	var err error
	if conv == nil || conv.Scope != "project" {
		res, err = a.assembleSingle(ctx, sc.skillGated(agent), sc)
	} else {
		res, err = a.assembleProjectConv(ctx, sc)
	}
	if err != nil {
		return nil, err
	}
	res.TaskUpstream = sc.UpstreamNodes
	return res, nil
}

// skillGated 会话级技能开关：enable_skills=false 时返回 Skills 置空的 Agent 副本。
// ComposeInstruction（注入指令）与 assembleTools（技能工具白名单）均读取 ag.Skills，
// 剥离后二者自然跳过，LoadedSkills 随之为空 → runner 不发出 skill.loaded 事件。
func (sc assembleScope) skillGated(ag *store.Agent) *store.Agent {
	if ag == nil || !sc.SkillsDisabled {
		return ag
	}
	cp := *ag
	cp.Skills = []string{}
	return &cp
}

// assembleSingle 单 Agent 装配（agent 直聊 / 项目 single 模式）。
func (a *Assembler) assembleSingle(ctx context.Context, ag *store.Agent, sc assembleScope) (*BuildResult, error) {
	b, err := a.buildOne(ctx, ag, sc)
	if err != nil {
		return nil, err
	}
	runner := adk.NewRunner(ctx, adk.RunnerConfig{Agent: b.Inst, EnableStreaming: true, CheckPointStore: a.CheckPoints})
	return &BuildResult{
		Runner:          runner,
		Agent:           b.Inst, // REQ-385/M181：TurnLoop 裸 Agent 同源
		AgentName:       ag.Name,
		ModelLabel:      b.Meta.ModelLabel,
		ConnID:          b.Meta.ConnID,
		SourceOf:        b.Meta.SourceOf,
		Warnings:        b.Meta.Warnings,
		LoadedSkills:    b.Meta.LoadedSkills,
		MaxIteration:    normalizeMaxIter(ag.MaxIteration), // REQ-311 A4：生效值透出（≤0 归一 25 不再只发生在 ADK 内部）
		OntoUnavailable: b.Meta.OntoUnavailable,
		Snapshot: snapshotOf("single", []map[string]any{
			agentSnapshotEntry("single", ag.Name, b.Meta.ModelLabel, b.Meta.SourceOf, b.Meta.LoadedSkills, a.mcpSnapshotOf(ag), b.Meta.Instruction),
		}),
	}, nil
}

// isSelfMCPEndpoint 判断 URL 是否指向本平台 /mcp 端点（环回主机 + 端口为本平台监听端口 +
// 路径恰为 /mcp）。防止 agent 配置本平台对外端点造成 agent→server→agent 链式递归（§6.13 安全边界）。
// REQ-214：路径须精确等于 /mcp——/connectors/{id}/mcp 等插件服务子路径不算自引用
// （指向插件服务的直通绕过由装配层 PluginEndpoint 前缀防线单独拦截）。
// REQ-206/M41 S2 真机修正：原「环回主机即自引用」过宽——本机任意端口的 /mcp 服务
// （如本机开发 MCP 桩）被误杀；收紧为端口须等于本平台监听端口（ADDR，默认 8080）。
func isSelfMCPEndpoint(raw string) bool {
	u := strings.TrimSpace(raw)
	rest := u
	if i := strings.Index(rest, "://"); i >= 0 {
		rest = rest[i+3:]
	}
	path := "/"
	if j := strings.Index(rest, "/"); j >= 0 {
		path = rest[j:]
	}
	if strings.TrimRight(path, "/") != "/mcp" {
		return false
	}
	host := rest
	if j := strings.Index(host, "/"); j >= 0 {
		host = host[:j]
	}
	if q := strings.Index(host, "?"); q >= 0 {
		host = host[:q]
	}
	h := strings.ToLower(host)
	port := ""
	if i := strings.LastIndex(h, ":"); i >= 0 {
		port = h[i+1:]
		h = h[:i]
	}
	if h != "localhost" && h != "127.0.0.1" && h != "0.0.0.0" && h != "::1" && h != "[::1]" {
		return false
	}
	return port == ownPlatformPort()
}

// ownPlatformPort 本平台监听端口（ADDR env，默认 8080；与 cmd/backend 启动口径一致）。
func ownPlatformPort() string {
	addr := strings.TrimSpace(os.Getenv("ADDR"))
	if addr == "" {
		return "8080"
	}
	if i := strings.LastIndex(addr, ":"); i >= 0 {
		return addr[i+1:]
	}
	return addr
}

// toolBundle 单 Agent 的工具装配产物。
type toolBundle struct {
	Tools        []einotool.BaseTool
	SourceOf     map[string]string
	Warnings     []string
	LoadedSkills []*store.Skill
	OntoIssue    *ontology.Issue // M8：本体 facade 不可达/方案停止（单次失败即降级，不重试风暴）
}

// assembleTools 工具合并管线（§6.8 M5 / §6.12 M9 技能 / §6.11 M9 MCP / §6.10 M8 本体）：
// 1) builtin 注册表按 agent.tools 勾选实例化；
// 2) 技能白名单（挂载且启用）并集补充，source=skill:{id}；
// 3) MCP servers 拉取远端工具，{server}__{tool} 前缀，source=mcp:{server}，失败降级告警；
// 4) 本体 facade（挂载运行方案时）onto_* 工具，source=ontology:facade，失败 ontology.unavailable 降级；
// function name 冲突先到先得 + 告警。
func (a *Assembler) assembleTools(ctx context.Context, ag *store.Agent, sc assembleScope) (*toolBundle, error) {
	// REQ-390②/M186 余项：装配管线步骤化（351 行单函数 → 8 个 step 方法；零行为变更——
	// 语句逐字搬移，工具装配顺序/去重/告警/包装层级全部保持；每步职责注释随步迁移）。
	tb := &toolBundle{Tools: []einotool.BaseTool{}, SourceOf: map[string]string{}, Warnings: []string{}}
	if err := a.stepBuiltinTools(ctx, ag, tb); err != nil {
		return nil, err
	}
	a.stepOnchatTools(ctx, ag, tb)
	a.stepSkillTools(ctx, ag, tb)
	a.stepMCPTools(ctx, ag, tb)
	a.stepOntologyTools(ctx, ag, sc, tb)
	a.stepFileTools(ctx, ag, sc, tb)
	a.stepConflictTools(ctx, ag, sc, tb)
	a.stepPlatformCLITool(ctx, ag, tb)
	a.stepHookWrap(ag, tb)
	if err := a.stepApprovalWrap(ctx, ag, sc, tb); err != nil {
		return nil, err
	}
	a.stepNormalizeAndGate(ctx, ag, sc, tb)
	return tb, nil
}

// step 1) builtin 勾选。
func (a *Assembler) stepBuiltinTools(ctx context.Context, ag *store.Agent, tb *toolBundle) error {
	composed, err := a.Tools.Compose(ctx, append([]string{}, ag.Tools...))
	if err != nil {
		return fmt.Errorf("compose tools: %w", err)
	}
	tb.Tools = append(tb.Tools, composed.Tools...)
	for k, v := range composed.SourceOf {
		tb.SourceOf[k] = v
	}
	tb.Warnings = append(tb.Warnings, composed.Warnings...)
	return nil
}

// step 1.5) 对话建本体能力开关（REQ-360/M161）：onchat_mode 非空 = 能力开启——装配层自动并入
// ontochat_* 四工具，与 Agent.Tools 手勾取并集（先到先得去重，存量手勾配置行为不变）；
// 来源标注 onchat（REQ-311 装配透镜可辨）。未开能力不装配=不静默改配置（03 §2.54 A）。
func (a *Assembler) stepOnchatTools(ctx context.Context, ag *store.Agent, tb *toolBundle) {
	if !(ag.OnchatMode != "" && a.Tools != nil) {
		return
	}
	for _, id := range tool.OnchatToolIDs {
		e, ok := a.Tools.Get(id)
		if !ok {
			tb.Warnings = append(tb.Warnings, fmt.Sprintf("对话建本体工具 %q 未注册，已跳过", id))
			continue
		}
		if _, dup := tb.SourceOf[e.Name]; dup {
			continue // 手勾或前序来源已装
		}
		bt, berr := e.New(ctx)
		if berr != nil {
			tb.Warnings = append(tb.Warnings, fmt.Sprintf("对话建本体工具 %q 实例化失败: %v", id, berr))
			continue
		}
		tb.Tools = append(tb.Tools, bt)
		tb.SourceOf[e.Name] = "onchat"
	}
}

// step 2) 技能白名单（M9 挂载生效）。
func (a *Assembler) stepSkillTools(ctx context.Context, ag *store.Agent, tb *toolBundle) {
	if a.Composer == nil {
		return
	}
	tb.LoadedSkills = a.Composer.LoadedSkills(ag)
	for _, sk := range tb.LoadedSkills {
		for _, tid := range sk.Tools {
			e, ok := a.Tools.Get(tid)
			if !ok {
				tb.Warnings = append(tb.Warnings, fmt.Sprintf("技能 %q 引用未知工具 %q，已跳过", sk.Name, tid))
				continue
			}
			if _, dup := tb.SourceOf[e.Name]; dup {
				continue // agent.tools 已勾选或前序技能已装
			}
			bt, berr := e.New(ctx)
			if berr != nil {
				tb.Warnings = append(tb.Warnings, fmt.Sprintf("技能 %q 工具 %q 实例化失败: %v", sk.Name, tid, berr))
				continue
			}
			tb.Tools = append(tb.Tools, bt)
			tb.SourceOf[e.Name] = "skill:" + sk.ID
		}
	}
}

// fetchMCPEndpoint 单端点拉取（步骤 3 的闭包提升为方法；REQ-131 自引用拦截/REQ-202 重试/
// REQ-224 connector.degraded 事件语义不变）。
func (a *Assembler) fetchMCPEndpoint(ctx context.Context, tb *toolBundle, name, target string, headers map[string]string) {
	// REQ-131/M18：拦截本平台 /mcp 自引用（防 agent→server→agent 循环递归）
	if isSelfMCPEndpoint(target) {
		tb.Warnings = append(tb.Warnings, fmt.Sprintf("MCP %s(%s) 指向本平台 /mcp 端点（自引用），已拒绝装配", name, target))
		return
	}
	var bts []einotool.BaseTool
	ferr := DoWithRetry(ctx, 2, func() error { // REQ-202 ④：幂等重试白名单（deadline/reset/5xx，N=2）
		var e error
		bts, e = tool.FetchMCPToolsWithHeaders(ctx, name, target, headers, mcpFetchTimeout)
		return e
	})
	if ferr != nil {
		tb.Warnings = append(tb.Warnings, fmt.Sprintf("MCP %s(%s) 连接失败（含幂等重试），本次运行不加载其工具: %v", name, target, ferr))
		// REQ-224/M52（51 号 W1）：connector.degraded 结构化事件（SSE+落库；run.started warnings 兼容保留）
		tool.EmitEvent(ctx, "connector.degraded", map[string]any{
			"connector": name, "target": target, "reason": ferr.Error(),
		})
		return
	}
	if len(bts) == 0 {
		tb.Warnings = append(tb.Warnings, fmt.Sprintf("MCP %s 未暴露任何工具", name))
		return
	}
	for _, bt := range bts {
		ti, ierr := bt.Info(ctx)
		if ierr != nil || ti == nil || ti.Name == "" {
			continue
		}
		if _, dup := tb.SourceOf[ti.Name]; dup {
			tb.Warnings = append(tb.Warnings, fmt.Sprintf("MCP 工具 %q 与已有工具重名，已跳过", ti.Name))
			continue
		}
		tb.Tools = append(tb.Tools, bt)
		tb.SourceOf[ti.Name] = "mcp:" + name
	}
}

// step 3) MCP 端点装配（M9 §6.11；REQ-214/M46 起挂载单元 server → 连接器实例）：
//
//	a.Connectors 引用（agent 级连接白名单）——mcp 直通走 config.url，kubernetes/ssh/devops 由
//	平台托管插件服务承载（同一条 MCP 客户端管线：{连接器实例名}__{tool} 前缀、审批/审计自动生效，
//	凭据服务端绑定不进工具参数）；ag.MCPServers 为存量兼容残留（启动迁移后为空，双保险保留）。
//	连接失败降级继续，不阻断运行。
func (a *Assembler) stepMCPTools(ctx context.Context, ag *store.Agent, tb *toolBundle) {
	if a.Store != nil {
		pluginBase := strings.TrimRight(a.PluginEndpoint, "/")
		for _, id := range ag.Connectors {
			c, cerr := a.Store.GetConnector(id)
			if cerr != nil {
				tb.Warnings = append(tb.Warnings, fmt.Sprintf("连接器 %q 不存在，已跳过", id))
				continue
			}
			var target string
			var headers map[string]string
			switch c.Kind {
			case store.ConnectorKindMCP:
				target, _ = c.Config["url"].(string)
				headers = a.mcpHeaders(c) // REQ-214 P2：认证头（凭据态解密；明文仅装配栈内存）
			case store.ConnectorKindStdio:
				// REQ-433/M229：stdio 桥接——spawn 本地 npx/node MCP server（工具清单+每调用
				// 独立 spawn 执行，零孤儿进程沿 MCP stdio stdin-close 约定）
				cfg, serr := tool.ParseStdioConfig(c.Config)
				if serr != nil {
					tb.Warnings = append(tb.Warnings, fmt.Sprintf("stdio 连接器 %s 配置不符: %v", c.Name, serr))
					continue
				}
				var bts []einotool.BaseTool
				if ferr := DoWithRetry(ctx, 2, func() error {
					var e error
					bts, e = tool.FetchStdioMCPTools(ctx, c.Name, cfg, mcpFetchTimeout)
					return e
				}); ferr != nil {
					tb.Warnings = append(tb.Warnings, fmt.Sprintf("stdio MCP %s spawn/装载失败（含幂等重试），本次运行不加载其工具: %v", c.Name, ferr))
					tool.EmitEvent(ctx, "connector.degraded", map[string]any{"connector": c.Name, "target": cfg.Command + " " + strings.Join(cfg.Args, " "), "reason": ferr.Error()})
					continue
				}
				for _, bt := range bts {
					ti, ierr := bt.Info(ctx)
					if ierr != nil || ti == nil || ti.Name == "" {
						continue
					}
					if _, dup := tb.SourceOf[ti.Name]; dup {
						continue
					}
					tb.Tools = append(tb.Tools, bt)
					tb.SourceOf[ti.Name] = "stdio:" + c.Name
				}
				continue
			case store.ConnectorKindA2A:
				// REQ-416/M212：a2a 连接器不进 MCP 工具管线——由 agent_as_tool 协作面消费
				//（assembleA2AMembers）；single/transfer 模式下如实告警不误报「缺连接目标」
				tb.Warnings = append(tb.Warnings, fmt.Sprintf("A2A 连接器 %s 仅在项目 agent_as_tool 协作面生效为外部成员，当前装配形态未消费", c.Name))
				continue
			case store.ConnectorKindKubernetes, store.ConnectorKindSSH, store.ConnectorKindDevops:
				// devops（REQ-554/M361 研发数据源）与 k8s/ssh 同由插件服务承载——此前漏在此分支外，
				// 落到「缺少连接目标」被跳过（授权后运行时一件工具都装不上）。
				if pluginBase == "" {
					tb.Warnings = append(tb.Warnings, fmt.Sprintf("连接器 %s（%s）需要插件服务但平台未启用（CONNECTOR_PLUGIN_ADDR），本次运行不加载其工具", c.Name, c.Kind))
					continue
				}
				target = pluginBase + "/connectors/" + c.ID + "/mcp"
			}
			if target == "" {
				tb.Warnings = append(tb.Warnings, fmt.Sprintf("连接器 %s 缺少连接目标配置，已跳过", c.Name))
				continue
			}
			// 授权防线：mcp 直通 URL 指向本平台插件服务 = 绕过连接器白名单，拒绝装配
			if c.Kind == store.ConnectorKindMCP && pluginBase != "" && strings.HasPrefix(target, pluginBase+"/") {
				tb.Warnings = append(tb.Warnings, fmt.Sprintf("MCP %s(%s) 指向本平台连接器插件服务（绕过连接器授权），已拒绝装配", c.Name, target))
				continue
			}
			a.fetchMCPEndpoint(ctx, tb, c.Name, target, headers)
		}
	}
	for _, ms := range ag.MCPServers {
		if ms.URL == "" {
			continue
		}
		a.fetchMCPEndpoint(ctx, tb, ms.Name, ms.URL, nil)
	}
}

// step 4) 本体 facade（M8 §6.10-1：挂载运行方案时并入 onto_* 工具；
// 单次失败即降级——ontology.unavailable 事件，不重试风暴，普通对话/知识库不受影响）
// REQ-366/M164 门控：facade 13 件扩展工具（spec CRUD/校验/CQ 基准）仅 Agent.OntoOps
// 开启时并入（默认关，存量零变化）；原 6 查询工具挂载即并入的既有语义不变。
func (a *Assembler) stepOntologyTools(ctx context.Context, ag *store.Agent, sc assembleScope, tb *toolBundle) {
	if !(len(sc.Mounts) > 0 && a.Ontology != nil) {
		return
	}
	bts, ferr := a.Ontology.FetchTools(ctx)
	if ferr != nil {
		tb.OntoIssue = &ontology.Issue{ProfileID: strings.Join(sc.Mounts, ","), Reason: ferr.Error()}
		return
	}
	for _, bt := range bts {
		ti, ierr := bt.Info(ctx)
		if ierr != nil || ti == nil || ti.Name == "" {
			continue
		}
		if tool.IsOntoOperationTool(ti.Name) && !ag.OntoOps {
			continue
		}
		if _, dup := tb.SourceOf[ti.Name]; dup {
			tb.Warnings = append(tb.Warnings, fmt.Sprintf("本体工具 %q 与已有工具重名，已跳过", ti.Name))
			continue
		}
		tb.Tools = append(tb.Tools, bt)
		tb.SourceOf[ti.Name] = "ontology:facade"
	}
}

// step 5) save_file 产物工具 + list_files/read_file 目录浏览读取（M11 §6.13 / REQ-102：
// 项目会话且文件根目录已配置时启用；写盘成功由 runner 依 tool.result 发 artifact.saved 事件）
// + 5.5) 通用原语（REQ-202/M38 Harness 执行面）：http_fetch / todo_write 常备装配；
// 文件原语（grep/glob/read_file/write_file）按「安全根」装配——项目会话沿用项目文件根
// （步骤内已装 read_file 等，SourceOf 去重不重复注册）；非项目会话用 agent.work_dir
// （fsutil 归一+IsAbsDir 校验），未配置则不装配（无根即无文件能力，安全边界不放松）。
// 来源标注 builtin；run_command 按 REQ-202 口径默认关（沙箱执行世界+绑定目录+审批三前置
// 中「沙箱内执行」未建，本期不装配，cmdGuard 规则表已在 hooks.go 先行）。
// + 5.55) run_command（REQ-225②/M53 沙箱执行纵深；REQ-202 B1 三前置全满足才装配）：
// ①沙箱执行世界（SANDBOX_EXEC_WORLD=1——agentd 容器内装配，docker.go Start 注入；
// 平台主进程宿主机世界禁入）②绑定目录（work_dir 已配置且随容器 volume 绑定）③审批
// 生效（danger/all——run_command 恒属危险清单，审批外层拦截）。任一不满足不装配；
// 沙箱世界内不满足时如实 warning（world 外静默——默认关语义，不噪声化）。
func (a *Assembler) stepFileTools(ctx context.Context, ag *store.Agent, sc assembleScope, tb *toolBundle) {
	if sc.ProjectID != "" && a.FilesRoot != "" && a.Store != nil {
		if sf, serr := tool.NewSaveFileTool(tool.SaveFileDeps{
			Store: a.Store, ProjectID: sc.ProjectID, ConversationID: sc.ConversationID, Root: a.FilesRoot,
		}); serr != nil {
			tb.Warnings = append(tb.Warnings, "save_file 工具实例化失败: "+serr.Error())
		} else if _, dup := tb.SourceOf["save_file"]; !dup {
			tb.Tools = append(tb.Tools, sf)
			tb.SourceOf["save_file"] = "builtin"
		}
		pd := tool.ProjectDirDeps{Store: a.Store, ProjectID: sc.ProjectID, FilesRoot: a.FilesRoot}
		if bt, berr := tool.NewListFilesTool(pd); berr != nil {
			tb.Warnings = append(tb.Warnings, "list_files 工具实例化失败: "+berr.Error())
		} else if _, dup := tb.SourceOf["list_files"]; !dup {
			tb.Tools = append(tb.Tools, bt)
			tb.SourceOf["list_files"] = "builtin"
		}
		if bt, berr := tool.NewReadFileTool(pd); berr != nil {
			tb.Warnings = append(tb.Warnings, "read_file 工具实例化失败: "+berr.Error())
		} else if _, dup := tb.SourceOf["read_file"]; !dup {
			tb.Tools = append(tb.Tools, bt)
			tb.SourceOf["read_file"] = "builtin"
		}
	}
	if _, dup := tb.SourceOf["http_fetch"]; !dup {
		if bt, ferr := tool.NewHTTPFetchTool(); ferr == nil {
			tb.Tools = append(tb.Tools, bt)
			tb.SourceOf["http_fetch"] = "builtin"
		}
	}
	if a.Store != nil && sc.ConversationID != "" {
		// REQ-668-79d0/M478-79d0：清单归属随运行入 ctx（RunID＋续跑语义）——patch 基线按轮封存的依据
		tri, _ := tool.TodoRunFromContext(ctx)
		if bt, terr := tool.NewTodoWriteTool(tool.TodoDeps{Store: a.Store, ConversationID: sc.ConversationID, RunID: tri.RunID, InheritPrev: tri.Inherit}); terr == nil {
			tb.Tools = append(tb.Tools, bt)
			tb.SourceOf["todo_write"] = "builtin"
		} else {
			tb.Warnings = append(tb.Warnings, "todo_write 工具实例化失败: "+terr.Error())
		}
	}
	if a.Composer != nil {
		if loaded := a.Composer.LoadedSkills(ag); len(loaded) > 0 {
			if bt, lerr := skill.NewLoadSkillTool(loaded); lerr == nil {
				if _, dup := tb.SourceOf["load_skill"]; !dup {
					tb.Tools = append(tb.Tools, bt)
					tb.SourceOf["load_skill"] = "builtin" // REQ-203：技能正文懒加载面
				}
			} else {
				tb.Warnings = append(tb.Warnings, "load_skill 工具实例化失败: "+lerr.Error())
			}
		}
	}
	if d := a.resolveWorkRoot(sc, ag); d != "" {
		deps := tool.DirToolDeps{Root: d}
		for _, mk := range []struct {
			name string
			new  func(tool.DirToolDeps) (einotool.BaseTool, error)
		}{
			{"grep", tool.NewGrepTool},
			{"glob", tool.NewGlobTool},
			{"write_file", tool.NewWriteFileTool},
			{"edit_file", tool.NewEditFileTool}, // REQ-629-178f/M437：字面精确编辑（写类 danger 档）
			{"read_file", tool.NewDirReadFileTool},
		} {
			if _, dup := tb.SourceOf[mk.name]; dup {
				continue
			}
			bt, terr := mk.new(deps)
			if terr != nil {
				tb.Warnings = append(tb.Warnings, mk.name+" 工具实例化失败: "+terr.Error())
				continue
			}
			tb.Tools = append(tb.Tools, bt)
			tb.SourceOf[mk.name] = "builtin"
		}
	}
	// 5.55) run_command：三前置（沙箱世界/绑定目录/审批档）。
	// REQ-630-041f/M438：沙箱世界口径完全不变；世界外新增主机形态——agent.host_exec 显式开关
	// （默认关）+绑定目录+审批 danger/all 同样三前置；**主机形态不是沙箱**（开关+审批+cmdGuard
	// 兜底，不宣称隔离），装配时 run.warning 诚实标注形态。
	execRoot := a.resolveWorkRoot(sc, ag)
	execApproval := ag.ToolApproval
	if sc.ToolApprovalOverride == "on" {
		execApproval = "all"
	} else if sc.ToolApprovalOverride == "off" {
		execApproval = ""
	}
	switch {
	case tool.SandboxExecWorld():
		switch {
		case execRoot == "":
			tb.Warnings = append(tb.Warnings, "run_command 未装配：work_dir 未配置（三前置之绑定目录缺失）")
		case execApproval != "danger" && execApproval != "all":
			tb.Warnings = append(tb.Warnings, "run_command 未装配：审批档未启用（danger/all；三前置之审批缺失）")
		default:
			if bt, rerr := tool.NewRunCommandTool(tool.RunCommandDeps{WorkDir: execRoot}); rerr == nil {
				if _, dup := tb.SourceOf["run_command"]; !dup {
					tb.Tools = append(tb.Tools, bt)
					tb.SourceOf["run_command"] = "builtin"
				}
			} else {
				tb.Warnings = append(tb.Warnings, "run_command 工具实例化失败: "+rerr.Error())
			}
		}
	case ag.HostExec: // 主机形态（REQ-630）
		switch {
		case execRoot == "":
			tb.Warnings = append(tb.Warnings, "run_command 未装配：work_dir 未配置（主机执行需绑定目录）")
		case execApproval != "danger" && execApproval != "all":
			tb.Warnings = append(tb.Warnings, "run_command 未装配：审批档未启用（主机执行需 danger/all）")
		default:
			if bt, rerr := tool.NewRunCommandTool(tool.RunCommandDeps{WorkDir: execRoot, HostExec: true}); rerr == nil {
				if _, dup := tb.SourceOf["run_command"]; !dup {
					tb.Tools = append(tb.Tools, bt)
					tb.SourceOf["run_command"] = "builtin"
					tb.Warnings = append(tb.Warnings, "主机命令执行已启用（host_exec）——run_command 在宿主机直接执行（非沙箱），danger/all 档逐调用审批+cmdGuard 兜底")
					for _, jt := range []struct {
						name string
						new  func() (einotool.BaseTool, error)
					}{
						{"job_output", tool.NewJobOutputTool},
						{"job_status", tool.NewJobStatusTool},
						{"job_kill", tool.NewJobKillTool},
					} {
						if jtbt, jerr := jt.new(); jerr == nil {
							if _, jdup := tb.SourceOf[jt.name]; !jdup {
								tb.Tools = append(tb.Tools, jtbt)
								tb.SourceOf[jt.name] = "builtin"
							}
						} else {
							tb.Warnings = append(tb.Warnings, jt.name+" 工具实例化失败: "+jerr.Error())
						}
					}
				}
			} else {
				tb.Warnings = append(tb.Warnings, "run_command 工具实例化失败: "+rerr.Error())
			}
		}
	}
	// REQ-666-9ef5/M476-9ef5：delete_file 删除原语——授权根内删除（词法+符号链接逃逸双闸）。
	// 装配闸同 run_command 的审批档口径：生效审批档 danger/all 才装配（删除作为显式授权能力——
	// 默认档模型看不到该工具，不产生「有工具被拒」的噪音）；danger 档逐调用审批（危险清单成员，
	// 豁免清单可免审）。与写类同根：项目=绑定目录/托管区、agent=work_dir、任务=任务工作目录。
	if execRoot != "" {
		switch {
		case execApproval != "danger" && execApproval != "all":
			tb.Warnings = append(tb.Warnings, "delete_file 未装配：删除需审批档 danger/all（显式授权后装配；danger 档逐调用确认，豁免清单可免审）")
		default:
			if bt, derr := tool.NewDeleteFileTool(tool.DirToolDeps{Root: execRoot}); derr == nil {
				if _, dup := tb.SourceOf["delete_file"]; !dup {
					tb.Tools = append(tb.Tools, bt)
					tb.SourceOf["delete_file"] = "builtin"
				}
			} else {
				tb.Warnings = append(tb.Warnings, "delete_file 工具实例化失败: "+derr.Error())
			}
		}
	}
}

// step 5.55) submit_review 方案分歧结构化识别（REQ-553/M360；107 号 §4.3①——「评审协议经
// 装配层注入」同缝 member_profile）：全agent 可用（工具仅在模型显式提交 disagree verdict 时
// 挂起，可用性本身无副作用）；Store 缺失不装配。
func (a *Assembler) stepConflictTools(ctx context.Context, ag *store.Agent, sc assembleScope, tb *toolBundle) {
	if a.Store == nil || sc.ConversationID == "" {
		return
	}
	pid := ""
	if sc.ProjectID != "" {
		pid = sc.ProjectID
	}
	sr, serr := tool.NewSubmitReviewTool(tool.SubmitReviewDeps{
		Store:          a.Store,
		ConversationID: sc.ConversationID,
		ProjectID:      pid,
		AgentID:        ag.ID,
		AgentName:      ag.Name,
	})
	if serr != nil {
		tb.Warnings = append(tb.Warnings, "submit_review 工具实例化失败: "+serr.Error())
		return
	}
	if _, dup := tb.SourceOf["submit_review"]; !dup {
		tb.Tools = append(tb.Tools, sr)
		tb.SourceOf["submit_review"] = "builtin"
	}
}

// step 5.6) platform_cli 管理面 CLI（REQ-561/M368；111 号——系统操作代理）：全agent 注册不进
// 默认集（内置平台助手经 assistantRequiredTools 并集自愈持有）；rw 审批由 stepApprovalWrap
// 外层按 danger 判定接管？——否：platform_cli 内部按 manifest 分级自挂起（rw 命令 StatefulInterrupt），
// 外层 approvalTool 对其豁免（grade 双闸之一在 CLI 侧）。二进制缺失不装配（诚实降级——HelpTool
// 缺失时助手自然回落 L0/L1 面）。
func (a *Assembler) stepPlatformCLITool(ctx context.Context, ag *store.Agent, tb *toolBundle) {
	pct, serr := tool.NewPlatformCLITool()
	if serr != nil {
		return // 二进制不可达——诚实不装配不告警（内置行 tools 列仍含名，Compose 未知名告警在 stepBuiltinTools 既有面）
	}
	if _, dup := tb.SourceOf["platform_cli"]; !dup {
		tb.Tools = append(tb.Tools, pct)
		tb.SourceOf["platform_cli"] = "builtin"
	}
}

// step 5.6) 工具 hooks 包装（REQ-202 ②：pre 守卫/post 观测，审批之外的确定性检查层；
// 包装在内层——审批在外层先生效，批准后才进 hook 守卫。REQ-232：链按 agent 级配置
// 构建（fetchGuard 启停+自定义 deny 规则；cmdGuard 随 run_command 接线生效））。
func (a *Assembler) stepHookWrap(ag *store.Agent, tb *toolBundle) {
	hooks := tool.BuildHookChain(&tool.AgentHookConfig{
		FetchGuardDisabled: ag.Hooks.FetchGuardDisabled,
		DenyRules:          convertDenyRules(ag.Hooks.DenyRules),
	})
	if !hooks.Empty() {
		for i, bt := range tb.Tools {
			tb.Tools[i] = hooks.Wrap(bt)
		}
	}
}

// step 6) 工具调用人工审批（REQ-14 恢复② / LG-8：Agent 开启 tool_approval=all 时，
// 本 Agent 的全部工具调用前挂起等待批准/拒绝，恢复数据 approve/deny 定向续跑。
// 注意：本列表天然不含成员智能体 AgentTool——它们在外层装配函数追加、协作编排非外部副作用）。
// REQ-231① 审批三档：""=off（不审批）| "danger"=危险清单（写类内置+连接器/mcp 非 read-only
// 前缀工具；read-only 免审）| "all"=全部工具。豁免清单/超时经 ApprovalPolicy 注入（②③）。
// REQ-231④ 生效策略透出（对话窗口/轨迹「当前生效审批档」显示；P-H2 治理）。
func (a *Assembler) stepApprovalWrap(ctx context.Context, ag *store.Agent, sc assembleScope, tb *toolBundle) error {
	approval := ag.ToolApproval
	if sc.ToolApprovalOverride == "on" {
		approval = "all"
	} else if sc.ToolApprovalOverride == "off" {
		approval = ""
	}
	if approval == "all" || approval == "danger" {
		policy := &tool.ApprovalPolicy{ExemptTools: ag.ApprovalExempt, TimeoutHours: ag.ApprovalTimeoutHours}
		for i, bt := range tb.Tools {
			ti, ierr := bt.Info(ctx)
			if ierr != nil {
				return fmt.Errorf("审批装配失败：无法读取工具信息: %w", ierr)
			}
			if ti == nil || ti.Name == "" {
				return fmt.Errorf("审批装配失败：工具名称为空")
			}
			if approval == "danger" && !tool.IsDangerousTool(ti.Name) {
				continue // danger 档只审危险清单（REQ-231①；read-only 免审）
			}
			if wrapped, ok := tool.NewApprovalTool(bt, ti.Name, policy); ok {
				tb.Tools[i] = wrapped
			} else {
				return fmt.Errorf("工具 %q 不支持人工审批（需要 InvokableTool 调用接口）；请更换支持审批的工具", ti.Name)
			}
		}
	}
	switch approval {
	case "danger":
		tb.Warnings = append(tb.Warnings, "审批策略：danger（仅危险工具需人工批准"+exemptNote(ag.ApprovalExempt)+"；生效来源："+approvalSource(sc.ToolApprovalOverride, ag.ToolApproval)+"）")
	case "all":
		tb.Warnings = append(tb.Warnings, "审批策略：all（全部工具需人工批准"+exemptNote(ag.ApprovalExempt)+"；生效来源："+approvalSource(sc.ToolApprovalOverride, ag.ToolApproval)+"）")
	}
	return nil
}

// step 7) 空参数归一化包装（toolargs.go：GLM 等 Anthropic 兼容端点空入参 tool_use 致命解析
// 失败的统一收口）+ 工具容错包装（toolerrors.go：执行失败错误回喂不炸 run，中断/取消透传）。
// step 8) REQ-213③ 装配期 gating：propose_assistant_config 为内置助手专属（apply 写内置行
// 配置）——非 builtin 行即使勾选/技能携带/MCP 同名也剔除并告警（治理收口，透明如实）。
func (a *Assembler) stepNormalizeAndGate(ctx context.Context, ag *store.Agent, sc assembleScope, tb *toolBundle) {
	// REQ-631-2cea/M439④：通用结果封顶（自封顶类跳过）——spill 目录=授权根（空=不落盘仅标注）
	spillDir := a.resolveWorkRoot(sc, ag)
	for i, bt := range tb.Tools {
		tb.Tools[i] = capToolIfNeeded(tolerantTool(normalizeEmptyArgsTool(bt)), spillDir)
	}
	if ag.IsBuiltin {
		return
	}
	const assistantOnly = "propose_assistant_config"
	kept := tb.Tools[:0]
	for _, bt := range tb.Tools {
		if info, ierr := bt.Info(ctx); ierr == nil && info != nil && info.Name == assistantOnly {
			delete(tb.SourceOf, assistantOnly)
			tb.Warnings = append(tb.Warnings, "工具 "+assistantOnly+" 为平台助手专属，已从本次装配剔除")
			continue
		}
		kept = append(kept, bt)
	}
	tb.Tools = kept
}

// exemptNote REQ-231②：豁免清单在策略文案中的附注。
func exemptNote(exempt []string) string {
	if len(exempt) == 0 {
		return ""
	}
	return "；豁免 " + strings.Join(exempt, "/")
}

// approvalSource REQ-231④：生效档来源（会话级覆盖 or agent 级配置）。
func approvalSource(override, agentLevel string) string {
	switch override {
	case "on":
		return "会话覆盖=on"
	case "off":
		return "会话覆盖=off"
	}
	return "agent 级=" + map[string]string{"": "off", "danger": "danger", "all": "all"}[agentLevel]
}

// mcpHeaders mcp 直通连接器的认证头（REQ-214 P2③：credentials.headers 凭据态解密注入
// FetchMCPTools——需鉴权的托管 MCP 服务解锁；无凭据/解析失败返回 nil 按无头直通）。
func (a *Assembler) mcpHeaders(c *store.Connector) map[string]string {
	if a.Box == nil || len(c.CredentialsEncrypted) == 0 {
		return nil
	}
	plain, err := a.Box.Decrypt(c.CredentialsEncrypted)
	if err != nil {
		return nil
	}
	var creds struct {
		Headers map[string]string `json:"headers"`
	}
	if json.Unmarshal([]byte(plain), &creds) != nil {
		return nil
	}
	return creds.Headers
}

// mcpSnapshotOf 装配快照的 mcp 字段（REQ-117 契约保持 name@target 形态）：
// 存量 MCPServers + 连接器实例。脱敏口径：kubernetes/ssh 连接器只透出实例名与类型
// （config/凭据服务端绑定，不进装配快照/模型上下文——REQ-214 验收断言点）。
func (a *Assembler) mcpSnapshotOf(ag *store.Agent) []store.MCPServer {
	out := append([]store.MCPServer{}, ag.MCPServers...)
	if a.Store == nil {
		return out
	}
	for _, id := range ag.Connectors {
		c, err := a.Store.GetConnector(id)
		if err != nil {
			continue
		}
		target := c.Kind + " 连接器"
		if c.Kind == store.ConnectorKindMCP {
			if u, ok := c.Config["url"].(string); ok {
				target = u
			}
		}
		out = append(out, store.MCPServer{Name: c.Name, URL: target})
	}
	return out
}

// agentSnapshotEntry REQ-117 装配快照的单 Agent 条目。
func agentSnapshotEntry(role, name, modelLabel string, src map[string]string, skills []*store.Skill, mcp []store.MCPServer, instruction string) map[string]any {
	tools := make([]map[string]string, 0, len(src))
	for toolName, source := range src {
		tools = append(tools, map[string]string{"name": toolName, "source": source})
	}
	skillNames := make([]string, 0, len(skills))
	for _, sk := range skills {
		skillNames = append(skillNames, sk.Name)
	}
	mcpUrls := make([]string, 0, len(mcp))
	for _, ms := range mcp {
		if ms.URL != "" {
			mcpUrls = append(mcpUrls, ms.Name+"@"+ms.URL)
		}
	}
	return map[string]any{
		"role": role, "name": name, "model": modelLabel,
		"tools": tools, "skills": skillNames, "mcp": mcpUrls,
		"instruction":          instruction,
		"instruction_segments": instructionSegments(instruction), // REQ-311 A2：提示词装配透镜（分段来源标注）
	}
}

func snapshotOf(mode string, agents []map[string]any) map[string]any {
	return map[string]any{"mode": mode, "agents": agents}
}

func copySourceOf(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func normalizeMaxIter(n int) int {
	if n <= 0 {
		return 25
	}
	return n
}

// BuildHistoryMessages 将对话历史转为 Eino 消息（多轮记忆还原）。
func BuildHistoryMessages(msgs []*store.Message) []*schema.Message {
	out := make([]*schema.Message, 0, len(msgs))
	for _, m := range msgs {
		switch m.Role {
		case "user":
			out = append(out, schema.UserMessage(m.Content))
		case "assistant":
			out = append(out, schema.AssistantMessage(m.Content, nil))
		case "system":
			out = append(out, schema.SystemMessage(m.Content))
		}
	}
	return out
}

// convertDenyRules store.AgentHooks.DenyRules → tool.AgentHookDenyRule（字段同形转换；
// REQ-232②——tool 不反向依赖 store，避免类型环）。
func convertDenyRules(rs []store.AgentHookDenyRule) []tool.AgentHookDenyRule {
	if len(rs) == 0 {
		return nil
	}
	out := make([]tool.AgentHookDenyRule, 0, len(rs))
	for _, r := range rs {
		out = append(out, tool.AgentHookDenyRule{Name: r.Name, ToolPattern: r.ToolPattern, ArgsPattern: r.ArgsPattern, Reason: r.Reason})
	}
	return out
}
