// Package chat 负责 Agent 运行时装配与执行。
// 每次运行按当前配置装配（配置驱动，验收5），支持单 Agent 直聊与项目多 Agent 协作（M4）。
// M9：技能挂载生效（§6.12 注入）+ MCP servers 工具装载（§6.11，失败降级）。
package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/adk/middlewares/patchtoolcalls"
	"github.com/cloudwego/eino/adk/middlewares/summarization"
	"github.com/cloudwego/eino/adk/prebuilt/planexecute"
	"github.com/cloudwego/eino/components/model"
	einotool "github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"

	"github.com/ontoagents/ontoagents/backend/internal/a2a"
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

// buildExtContext REQ-430/M226：外部成员委派上下文供给闭包——按会话能力组装三源：
// ①项目文件清单（ProjectID+FilesRoot，静态惰性一次）②知识库检索（会话挂载 KB，按任务文本
// 检索 top-k 渲染文本）③本体概念（挂载运行方案 guide 摘要截 2000）。任一源失败降级空串不阻断
// （与 recallKB 降级口径一致）。返回 nil=会话无可用源。
func (a *Assembler) buildExtContext(ctx context.Context, conv *store.Conversation, mounts []string) func(context.Context, string) string {
	var sources []func(ctx context.Context, task string) string
	if conv.ProjectID != nil && *conv.ProjectID != "" && a.FilesRoot != "" && a.Store != nil {
		if root, err := tool.ProjectDirRoot(tool.ProjectDirDeps{Store: a.Store, ProjectID: *conv.ProjectID, FilesRoot: a.FilesRoot}); err == nil && root != "" {
			sources = append(sources, func(context.Context, string) string {
				return projectFileSummary(root)
			})
		}
	}
	if conv.EnableKB && conv.KBID != nil && *conv.KBID != "" && a.KBRetriever != nil && a.Store != nil {
		kbID := *conv.KBID
		topK, minScore := conv.TopK, conv.MinScore
		if topK <= 0 {
			topK = 4 // 检索命中注入上限（成员上下文贵在精炼）
		}
		sources = append(sources, func(ctx context.Context, task string) string {
			kbcfg, err := a.Store.GetKnowledgeBase(kbID)
			if err != nil {
				return ""
			}
			text, err := a.KBRetriever(ctx, kbcfg, task, topK, minScore)
			if err != nil || strings.TrimSpace(text) == "" {
				return ""
			}
			return "# 知识库检索命中（按任务自动检索）\n" + text
		})
	}
	if len(mounts) > 0 && a.Ontology != nil {
		sources = append(sources, func(ctx context.Context, _ string) string {
			// REQ-619/M427：多选逐方案取指引分段拼接（单选=一段，语义不变）
			var parts []string
			for _, m := range mounts {
				guide, err := a.Ontology.FetchGuide(ctx, m, "")
				if err != nil || strings.TrimSpace(guide) == "" {
					continue
				}
				g := strings.TrimSpace(guide)
				if len(g) > 2000 {
					g = g[:2000] + "…（guide 已截断）"
				}
				parts = append(parts, "## 方案 "+m+"\n"+g)
			}
			if len(parts) == 0 {
				return ""
			}
			return "# 本体概念（挂载运行方案指引摘要）\n" + strings.Join(parts, "\n\n")
		})
	}
	if len(sources) == 0 {
		return nil
	}
	return func(ctx context.Context, task string) string {
		var b strings.Builder
		for _, src := range sources {
			if seg := strings.TrimSpace(src(ctx, task)); seg != "" {
				b.WriteString(seg + "\n")
			}
		}
		if b.Len() == 0 {
			return ""
		}
		return "# 平台注入的项目上下文（随本任务提供给外部成员，仅供参考）\n" + b.String()
	}
}

// projectFileSummary 项目文件清单摘要（相对路径+大小，字典序上限 30 条——外部成员的项目视野）。
func projectFileSummary(root string) string {
	var names []string
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d == nil {
			return nil
		}
		if d.IsDir() {
			if name := d.Name(); name == ".git" || name == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return nil
		}
		if info, ierr := d.Info(); ierr == nil {
			names = append(names, fmt.Sprintf("- %s（%d B）", rel, info.Size()))
		} else {
			names = append(names, "- "+rel)
		}
		return nil
	})
	if len(names) == 0 {
		return ""
	}
	sort.Strings(names)
	const capN = 30
	head := names
	tail := ""
	if len(names) > capN {
		head = names[:capN]
		tail = fmt.Sprintf("\n（共 %d 个文件，仅列前 %d）", len(names), capN)
	}
	return "# 项目文件清单\n" + strings.Join(head, "\n") + tail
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

// assembleProjectConv 项目会话装配（@ 点名注入→项目加载→按协作模式装配）。
func (a *Assembler) assembleProjectConv(ctx context.Context, sc assembleScope) (*BuildResult, error) {
	sc.Mentions = MentionTargetsFromCtx(ctx) // REQ-623：@ 点名（mention 分散模式/既有模式直投增强）
	if sc.ProjectID == "" {
		return nil, fmt.Errorf("project conversation missing project_id")
	}
	p, err := a.Store.GetProject(sc.ProjectID)
	if err != nil {
		return nil, fmt.Errorf("load project: %w", err)
	}
	return a.assembleProject(ctx, p, sc)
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

// assembleProject 项目多 Agent 装配（§6.4：agent_as_tool 推荐 / transfer 对照 / single）。
// workflow_mode 非 free 时告警降级为 free（工作流编排 P1 后续）。
func (a *Assembler) assembleProject(ctx context.Context, p *store.Project, sc assembleScope) (*BuildResult, error) {
	members, err := a.Store.ListProjectAgents(p.ID)
	if err != nil {
		return nil, fmt.Errorf("load project members: %w", err)
	}
	if len(members) == 0 {
		return nil, fmt.Errorf("项目还没有成员智能体，请先在项目配置中添加成员")
	}

	// 协调者：优先 project.coordinator，缺省第一个成员
	coordID := p.Coordinator
	if coordID == "" {
		coordID = members[0].AgentID
	}
	var warns []string

	var coord *store.Agent
	var subs []*store.Agent
	var all []*store.Agent // REQ-623：全量成员（coord+subs）——@ 点名装配按 id 检索
	for _, m := range members {
		ag, gerr := a.Store.GetAgent(m.AgentID)
		if gerr != nil {
			return nil, fmt.Errorf("load member agent %s: %w", m.AgentID, gerr)
		}
		ag = sc.skillGated(ag) // 会话级技能开关：项目成员同样受控
		all = append(all, ag)
		if m.AgentID == coordID {
			coord = ag
			continue
		}
		subs = append(subs, ag)
	}
	if coord == nil {
		// coordinator 指向的 Agent 不在成员表（数据不一致）：首个成员兜底
		coord, err = a.Store.GetAgent(members[0].AgentID)
		if err != nil {
			return nil, err
		}
		coord = sc.skillGated(coord)
		warns = append(warns, fmt.Sprintf("项目协调者 %q 不在成员列表，已回退首个成员", p.Coordinator))
	}

	// REQ-623/M433：@ 点名定向路由——mention 分散模式（collab_mode=mention，@ 唯一触发）与
	// 既有模式 @ 直投增强（跳过协调者首轮路由）共用分支；显式点名优先于工作流编排（用户意图最高）。
	if p.CollabMode == "mention" || len(sc.Mentions) > 0 {
		return a.assembleMention(ctx, p, coord, all, sc, warns)
	}

	// REQ-205/M40：workflow_mode 兑现——sequential/parallel/loop 走 ADK 工作流原语
	//（确定性编排，成员即节点；free=自由协作按 collab_mode 分发）
	// REQ-455/M251：plan_execute=计划执行工作流模板（adk prebuilt planexecute）——
	// 协调者=计划器/重规划器，首个成员=执行器（模型+工具面生效）
	// REQ-567/M374：dag=第 6 值入白名单（动态工作流编排批 WF-⑥——plan_execute 演进终点被 dag 取代）
	if p.WorkflowMode != "" && p.WorkflowMode != "free" && p.WorkflowMode != "sequential" && p.WorkflowMode != "parallel" && p.WorkflowMode != "loop" && p.WorkflowMode != "plan_execute" && p.WorkflowMode != "dag" {
		warns = append(warns, fmt.Sprintf("未知工作流模式 %q，按自由协作处理", p.WorkflowMode))
	}
	if p.WorkflowMode == "dag" {
		// WF-⑥ v1：dag 计划生成随 REQ-552/M377+（规划者产计划 JSON→WF-① 校验+WF-② Runner 执行，
		// 113 号归一路线 A）——当前装配诚实降级 free 并告警（沿未知值降级先例 :348-350）
		warns = append(warns, "dag 模式的执行计划生成随 REQ-552 交付（M377+）——本次运行按自由协作处理")
	}
	if p.WorkflowMode == "plan_execute" {
		// REQ-567/M374（79 号 product#6 顺手件）：plan_execute 冻结标注——演进终点被 dag 取代
		//（先双轨存量零迁移——拍板项⑥；官方口径=NOT RECOMMENDED for new projects）
		warns = append(warns, "plan_execute 已冻结（演进终点被 dag 取代）——存量可用，新项目建议 free/sequential 或待 dag（REQ-552）")
		// 节点序沿工作流约定：协调者首个 + 其余按成员名稳定序；执行器=首个成员
		var execNode *store.Agent
		rest := make([]*store.Agent, 0, len(members))
		for _, m := range members {
			ag, gerr := a.Store.GetAgent(m.AgentID)
			if gerr != nil {
				return nil, fmt.Errorf("load workflow node %s: %w", m.AgentID, gerr)
			}
			if m.AgentID == coordID {
				execNode = sc.skillGated(ag)
				continue
			}
			rest = append(rest, sc.skillGated(ag))
		}
		sort.Slice(rest, func(i, j int) bool { return rest[i].Name < rest[j].Name })
		// 语义：协调者=计划器/重规划器（其指令不进预置 planner prompt——诚实告警）；
		// 执行器=首个成员（有协调者兼任成员时取协调者，否则首个名序成员）
		exec := execNode
		if exec == nil && len(rest) > 0 {
			exec = rest[0]
		}
		if exec != nil {
			return a.assemblePlanExecute(ctx, coord, exec, warns, sc)
		}
		// 无成员可用=缺执行器：诚实告警后落穿自由协作分发（沿未知模式同型降级）
		warns = append(warns, "plan_execute 模式需要至少 1 个项目成员作为执行器，按自由协作处理")
	}
	if p.WorkflowMode == "sequential" || p.WorkflowMode == "parallel" || p.WorkflowMode == "loop" {
		// 工作流节点=协调者首个 + 其余按成员名稳定序（确定性拓扑，无 LLM 路由；
		// agent_id 为随机十六进制不可作序——名字序对用户可预期）
		var coordNode *store.Agent
		rest := make([]*store.Agent, 0, len(members))
		for _, m := range members {
			ag, gerr := a.Store.GetAgent(m.AgentID)
			if gerr != nil {
				return nil, fmt.Errorf("load workflow node %s: %w", m.AgentID, gerr)
			}
			if m.AgentID == coordID {
				coordNode = sc.skillGated(ag)
				continue
			}
			rest = append(rest, sc.skillGated(ag))
		}
		sort.Slice(rest, func(i, j int) bool { return rest[i].Name < rest[j].Name })
		wfMembers := rest
		if coordNode != nil {
			wfMembers = append([]*store.Agent{coordNode}, rest...)
		}
		return a.assembleWorkflow(ctx, p.WorkflowMode, coord, wfMembers, warns, sc)
	}

	mode := p.CollabMode
	if mode == "" {
		mode = "agent_as_tool"
	}
	if len(subs) == 0 {
		if mode != "single" {
			warns = append(warns, "项目仅有一个成员，按单 Agent 运行")
		}
		mode = "single"
	}

	switch mode {
	case "agent_as_tool":
		return a.assembleAgentAsTool(ctx, coord, subs, warns, sc)
	case "transfer":
		return a.assembleTransfer(ctx, coord, subs, warns, sc)
	case "single":
		return a.assembleSingle(ctx, coord, sc)
	default:
		return nil, fmt.Errorf("不支持的协作模式 %q", p.CollabMode)
	}
}

// assembleMention REQ-623/M433：@ 点名装配——被点名成员按提及顺序全部执行：
// 1 人（本地）=assembleSingle 同管线直跑；多人=ADK SequentialAgent（后者可见前者回答，群聊语义）；
// 外部成员（协调者 a2a/cli 连接器）与本地成员同列（externalMemberAgent 适配器复用，事件沿
// AgentName 流转）。mention 分散模式下无点名拒绝（防御路径——API 层已在 SSE 前拦截返回 400）；
// 工作流编排不消费（语义依赖协调者，告警如实注）。外部节点无审批面沿 workflow 轨同口径。
func (a *Assembler) assembleMention(ctx context.Context, p *store.Project, coord *store.Agent, members []*store.Agent, sc assembleScope, warns []string) (*BuildResult, error) {
	if len(sc.Mentions) == 0 {
		return nil, fmt.Errorf("分散模式（@ 点名）：请 @ 指定要回答的成员后发送（输入 @ 唤出成员菜单）")
	}
	if p.CollabMode == "mention" && p.WorkflowMode != "" && p.WorkflowMode != "free" {
		warns = append(warns, fmt.Sprintf("mention 分散模式不消费工作流编排 %q（编排语义依赖协调者）——按 @ 顺序执行", p.WorkflowMode))
	}
	byID := make(map[string]*store.Agent, len(members))
	for _, m := range members {
		byID[m.ID] = m
	}
	// 外部成员池（仅被点名者入选——mention 语义=显式点名，不做连接器自动追加）
	extByName := map[string]adk.Agent{}
	extSrc := map[string]string{}
	if coord != nil {
		extAgents, _, extWarns := a.assembleExternalMemberAgents(ctx, coord, extSrc, externalMemberApproval(coord, sc), sc, "mention")
		for _, ag := range extAgents {
			extByName[ag.Name(ctx)] = ag
		}
		if len(extAgents) > 0 {
			warns = append(warns, extWarns...)
		}
	}
	insts := make([]adk.Agent, 0, len(sc.Mentions))
	nodeNames := make([]string, 0, len(sc.Mentions))
	entries := make([]map[string]any, 0, len(sc.Mentions)+1)
	src := map[string]string{}
	semanticNote := "@ 点名模式：被点名成员按提及顺序直接执行（无协调者路由；多人顺序执行后者可见前者回答）"
	allWarns := append(append([]string{}, warns...), semanticNote)
	// 单本地成员捷径用（assembleSingle 自建结果——mention 层告警须手工合并保留）
	mentionWarns := append(append([]string{}, warns...), semanticNote)
	loaded := []*store.Skill{}
	var missing []string
	singleLocalID := "" // 唯一命中且为本地成员时记录（单跑捷径用——命中项可能非 Mentions[0]）
	for _, t := range sc.Mentions {
		if t.AgentID != "" { // 本地成员
			ag := byID[t.AgentID]
			if ag == nil {
				missing = append(missing, t.AgentID)
				continue
			}
			ag = sc.skillGated(ag)
			if err := requireAgentToolFields(ag); err != nil {
				return nil, err
			}
			mb, berr := a.buildOne(ctx, ag, sc)
			if berr != nil {
				return nil, fmt.Errorf("build mention member %q: %w", ag.Name, berr)
			}
			insts = append(insts, mb.Inst)
			nodeNames = append(nodeNames, ag.Name)
			singleLocalID = ag.ID
			entries = append(entries, agentSnapshotEntry("mention", ag.Name, mb.Meta.ModelLabel, mb.Meta.SourceOf, mb.Meta.LoadedSkills, a.mcpSnapshotOf(ag), mb.Meta.Instruction))
			src[ag.Name] = "agent:" + ag.ID
			for k, v := range mb.Meta.SourceOf {
				if _, dup := src[k]; !dup {
					src[k] = v
				}
			}
			allWarns = append(allWarns, mb.Meta.Warnings...)
			loaded = appendLoadedSkills(loaded, mb.Meta.LoadedSkills)
			continue
		}
		ag := extByName[t.ExtName] // 外部成员（a2a/cli）
		if ag == nil {
			missing = append(missing, t.ExtName)
			continue
		}
		insts = append(insts, ag)
		nodeNames = append(nodeNames, t.ExtName)
		entries = append(entries, agentSnapshotEntry("mention", t.ExtName, "外部成员", map[string]string{t.ExtName: extSrc[t.ExtName]}, nil, nil, ""))
		src[t.ExtName] = extSrc[t.ExtName]
	}
	if len(insts) == 0 {
		return nil, fmt.Errorf("@ 点名未命中任何项目成员（本地成员或协调者外部成员）：%s", strings.Join(missing, "、"))
	}
	if len(missing) > 0 {
		allWarns = append(allWarns, fmt.Sprintf("@ 点名未命中：%s（已忽略，其余照常执行）", strings.Join(missing, "、")))
	}
	// 单本地成员=assembleSingle 同管线（标准单跑结果——模型标签/迭代上限/快照全一致）；
	// mention 层告警（语义注+工作流编排不消费等）合并保留
	if len(insts) == 1 && singleLocalID != "" {
		rt, serr := a.assembleSingle(ctx, sc.skillGated(byID[singleLocalID]), sc)
		if serr != nil {
			return nil, serr
		}
		rt.Warnings = append(mentionWarns, rt.Warnings...)
		return rt, nil
	}
	root := insts[0]
	rootName, rootLabel := nodeNames[0], "mention("+nodeNames[0]+")"
	if len(insts) > 1 {
		wf, err := adk.NewSequentialAgent(ctx, &adk.SequentialAgentConfig{Name: "mention_sequential", Description: "@ 点名按提及顺序执行", SubAgents: insts})
		if err != nil {
			return nil, fmt.Errorf("build mention sequential agent: %w", err)
		}
		root = wf
		rootName, rootLabel = "mention_sequential", "mention(seq:"+strings.Join(nodeNames, "→")+")"
	}
	runner := adk.NewRunner(ctx, adk.RunnerConfig{Agent: root, EnableStreaming: true, CheckPointStore: a.CheckPoints})
	return &BuildResult{
		Runner: runner, Agent: root, AgentName: rootName,
		ModelLabel: rootLabel, ConnID: "",
		SourceOf: src, Warnings: allWarns, LoadedSkills: loaded,
		MaxIteration: 0,
		Snapshot:     snapshotOf("mention", entries),
		Workflow:     &WorkflowMeta{Mode: rootName, Nodes: nodeNames},
	}, nil
}

// assembleAgentAsTool 协调者以工具形式调用成员（推荐路径，ADK AgentTool）。
func (a *Assembler) assembleAgentAsTool(ctx context.Context, coord *store.Agent, subs []*store.Agent, warns []string, sc assembleScope) (*BuildResult, error) {
	// 协调者基础装配（模型 + 技能 + MCP + 勾选工具）
	cm, label, connID, err := a.buildModel(ctx, coord)
	if err != nil {
		return nil, fmt.Errorf("build coordinator: %w", err)
	}
	tbc, err := a.assembleTools(ctx, coord, sc)
	if err != nil {
		return nil, fmt.Errorf("compose coordinator tools: %w", err)
	}
	tools := append([]einotool.BaseTool{}, tbc.Tools...)
	src := copySourceOf(tbc.SourceOf)
	allWarns := append(append([]string{}, tbc.Warnings...), warns...)
	loaded := appendLoadedSkills(nil, tbc.LoadedSkills)

	// 成员 → AgentTool（成员全量装配：各自模型/技能/MCP/工具；ADK 要求 Name/Description 非空）
	entries := make([]map[string]any, 0, len(subs)+1)
	for _, s := range subs {
		if err := requireAgentToolFields(s); err != nil {
			return nil, err
		}
		sb, berr := a.buildOne(ctx, s, sc)
		if berr != nil {
			return nil, fmt.Errorf("build member %q: %w", s.Name, berr)
		}
		entries = append(entries, agentSnapshotEntry("member", s.Name, sb.Meta.ModelLabel, sb.Meta.SourceOf, sb.Meta.LoadedSkills, a.mcpSnapshotOf(s), sb.Meta.Instruction))
		// REQ-385/M181：成员委派异步汇流——delegate_async 成员转后台委派底盘（DelegateManager，
		// 与 delegate_background 同编排层），协调者不阻塞（delegate_status/collect 跟进）；
		// REQ-319 A1/A2/A3 同步包装保持缺省路径（错误降级回喂+per-member 超时+委派单事件）
		if s.DelegateAsync && a.Delegates != nil {
			if parent, perr := a.Store.GetConversation(sc.ConversationID); perr == nil {
				tools = append(tools, normalizeEmptyArgsTool(newAsyncDelegateTool(a.Delegates, s, parent)))
				allWarns = append(allWarns, fmt.Sprintf("成员 %q 已按 delegate_async 装配为后台异步委派（协调者不阻塞，结果经 delegate_status/collect 跟进）", s.Name))
			} else {
				allWarns = append(allWarns, fmt.Sprintf("成员 %q delegate_async 生效失败（父会话不可得：%s）——回落同步委派", s.Name, perr.Error()))
				tools = append(tools, normalizeEmptyArgsTool(newDelegateTool(adk.NewAgentTool(ctx, sb.Inst), s.Name, time.Duration(s.DelegateTimeoutSeconds)*time.Second)))
			}
		} else {
			tools = append(tools, normalizeEmptyArgsTool(newDelegateTool(adk.NewAgentTool(ctx, sb.Inst), s.Name, time.Duration(s.DelegateTimeoutSeconds)*time.Second)))
		}
		for k, v := range sb.Meta.SourceOf {
			if _, dup := src[k]; !dup {
				src[k] = v
			}
		}
		allWarns = append(allWarns, sb.Meta.Warnings...)
		loaded = appendLoadedSkills(loaded, sb.Meta.LoadedSkills)
		src[s.Name] = fmt.Sprintf("agent:%s", s.ID) // AgentTool 的 function name = 成员名
	}

	// REQ-426/M222：外部 A2A 成员（协调者 kind=a2a 连接器）进入协作面——工具描述自注册握手
	// 卡片合成，执行走 message/send+tasks/get 轮询，失败沿 REQ-319 语义降级回喂
	a2aTools, a2aEntries, a2aWarns := a.assembleA2AMembers(ctx, coord, src, sc)
	// REQ-427/M223：外部成员治理拉齐——审批档解析（对话级覆盖 > Agent 级，与 stepApprovalWrap 同序）
	memberApproval := externalMemberApproval(coord, sc)
	cliTools, cliEntries, cliWarns := a.assembleCLIMembers(ctx, coord, src, memberApproval, sc)
	tools = append(tools, a2aTools...)
	entries = append(entries, a2aEntries...)
	allWarns = append(allWarns, a2aWarns...)
	tools = append(tools, cliTools...)
	entries = append(entries, cliEntries...)
	allWarns = append(allWarns, cliWarns...)
	// REQ-427/M223①：审批对外部成员（CLI/A2A）委派调用生效（审计半边已通用覆盖——
	// tool.call/tool.result 随 SourceOf=cli:{id}/a2a:{id} 落 run_event）
	allWarns = append(allWarns, a.approveExternalMembers(ctx, coord, memberApproval, src, tools)...)

	// REQ-208/M42 余项：可继续子 Agent 工具族（后台委派/steer/collect/打断/冷恢复）——
	// 与上方一次性同步委派并列，长任务走 delegate_background 不阻塞协调者
	if a.Delegates != nil {
		if dts := delegateBackgroundTools(DelegateToolDeps{
			Manager: a.Delegates, Store: a.Store, ParentConvID: sc.ConversationID, Members: subs,
		}); len(dts) > 0 {
			for _, dt := range dts {
				if ti, ierr := dt.Info(ctx); ierr == nil && ti != nil && ti.Name != "" {
					if _, dup := src[ti.Name]; dup {
						continue
					}
					src[ti.Name] = "builtin:delegate"
				}
				tools = append(tools, normalizeEmptyArgsTool(dt))
			}
			allWarns = append(allWarns, "已装配后台委派工具族（delegate_background/status/steer/collect/interrupt/continue）——长任务建议后台委派，可插话引导与冷恢复")
		}
	}

	sc.ToolNames = src // REQ-665：基础提示词条件纪律段依据（含协调者自有工具面）
	coordInstruction := a.composeInstructionWithScope(coord, sc)
	inst, err := newChatModelAgent(ctx, coord.Name, coord.Description, coordInstruction, coord.MaxIteration, cm, tools, a.buildModelFailover(ctx, coord), a.summarizeTriggerTokens(ctx, coord))
	if err != nil {
		return nil, err
	}
	entries = append(entries, agentSnapshotEntry("coordinator", coord.Name, label, tbc.SourceOf, tbc.LoadedSkills, a.mcpSnapshotOf(coord), coordInstruction))
	runner := adk.NewRunner(ctx, adk.RunnerConfig{Agent: inst, EnableStreaming: true, CheckPointStore: a.CheckPoints})
	return &BuildResult{
		Runner: runner, Agent: inst, AgentName: coord.Name,
		ModelLabel: label, ConnID: connID,
		SourceOf: src, Warnings: allWarns, LoadedSkills: loaded,
		MaxIteration: normalizeMaxIter(coord.MaxIteration), // REQ-311 A4：协调者生效迭代上限
		Snapshot:     snapshotOf("agent_as_tool", entries),
	}, nil
}

// a2aMemberSpec 外部 A2A 成员装配规格（REQ-446/M242：agent_as_tool 委派工具轨与 workflow 节点/
// transfer 转移目标轨共用同一装配判定与执行 deps——两轨不漂移；src 注册与快照条目由消费方
// 在构建成功后落）。
type a2aMemberSpec struct {
	Deps      a2aMemberDeps
	Label     string
	Source    string            // src 注册值（a2a:{connector_id}）
	SourceMap map[string]string // 快照条目来源（成员名 → a2a:{endpoint}）
}

// assembleA2AMemberSpecs 外部 A2A 成员装配判定（REQ-416/M212 主体，REQ-446/M242 抽规格）：
// 协调者 kind=a2a 连接器逐个合成 deps（工具名=连接器实例名，冲突加 -a2a 后缀并告警；工具描述
// 自注册握手卡片合成；凭据头沿 credentials.headers 先例；轮询间隔 config.poll_interval_seconds
// 缺省 2s）。装配期不拨号（注册/测试期已真握手）——卡片缺失按通用描述降级并告警。
func (a *Assembler) assembleA2AMemberSpecs(ctx context.Context, coord *store.Agent, src map[string]string, sc assembleScope) ([]*a2aMemberSpec, []string) {
	var specs []*a2aMemberSpec
	var warns []string
	if a.Store == nil {
		return nil, warns
	}
	claimed := map[string]bool{} // 本批已占用名（src 注册在消费方构建成功后落，规格层自管去重）
	for _, id := range coord.Connectors {
		c, cerr := a.Store.GetConnector(id)
		if cerr != nil || c == nil || c.Kind != store.ConnectorKindA2A {
			continue
		}
		endpoint, _ := c.Config["url"].(string)
		if endpoint == "" {
			warns = append(warns, fmt.Sprintf("A2A 连接器 %s 缺 config.url，未装配为外部成员", c.Name))
			continue
		}
		// REQ-624/M470：装配侧自环拦截（对称 MCP fetchMCPEndpoint 拒绝）——指向本平台 A2A 面
		// 会造成 agent→本平台→agent 委派回环
		if IsSelfA2AEndpoint(endpoint) {
			warns = append(warns, fmt.Sprintf("A2A 连接器 %s(%s) 指向本平台 A2A 面（自引用），已拒绝装配为外部成员", c.Name, endpoint))
			continue
		}
		name := c.Name
		if _, dup := src[name]; dup || claimed[name] {
			name = name + "-a2a"
			warns = append(warns, fmt.Sprintf("A2A 外部成员与内部成员重名，工具名改为 %s", name))
		}
		claimed[name] = true
		pollSec := 2.0
		if v, ok := c.Config["poll_interval_seconds"].(float64); ok && v > 0 {
			pollSec = v
		}
		// REQ-659/M467：按对端卡片的 supportedInterfaces 协商端点与协议版本（装配期不拨号，只读注册
		// 握手落库的卡片）；没有可用卡片按 0.3＋配置端点
		negotiated, incompatible := a2a.Negotiate(c.CardJSON, endpoint)
		if incompatible {
			warns = append(warns, fmt.Sprintf("A2A 连接器 %s 的卡片声明的接口本平台都不支持（只支持 JSON-RPC 绑定的 0.3／1.0），按 0.3 访问配置端点", c.Name))
		}
		if negotiated.Foreign {
			warns = append(warns, fmt.Sprintf("A2A 连接器 %s 的卡片把接口指向别处（与配置端点不同源），沿用配置端点", c.Name))
		}
		injectAuto, _ := c.Config["context_injection"].(string)
		streaming := false
		if p := ExternalMemberProfile(c, nil); p != nil {
			if v, ok := p["streaming"].(bool); ok {
				streaming = v // REQ-432①：对端流式能力随行（card capabilities.streaming）
			}
		}
		specs = append(specs, &a2aMemberSpec{
			Deps: a2aMemberDeps{
				Name: name, Endpoint: negotiated.Endpoint, Version: negotiated.Version, Tenant: negotiated.Tenant,
				Headers:  a.mcpHeaders(c),
				CardJSON: c.CardJSON, PollSec: pollSec, Streaming: streaming,
				DecorateTask: extContextDecorator(sc, injectAuto), // REQ-430/M226：上下文注入装饰
			},
			Label:     "A2A 外部智能体",
			Source:    "a2a:" + c.ID,
			SourceMap: map[string]string{name: "a2a:" + endpoint},
		})
	}
	return specs, warns
}

// assembleA2AMembers 外部 A2A 成员装配（工具轨，agent_as_tool 消费）：规格 → 委派工具。
func (a *Assembler) assembleA2AMembers(ctx context.Context, coord *store.Agent, src map[string]string, sc assembleScope) ([]einotool.BaseTool, []map[string]any, []string) {
	var tools []einotool.BaseTool
	var entries []map[string]any
	specs, warns := a.assembleA2AMemberSpecs(ctx, coord, src, sc)
	for _, sp := range specs {
		bt, terr := newA2AMemberTool(sp.Deps)
		if terr != nil {
			warns = append(warns, fmt.Sprintf("A2A 外部成员 %s 工具构建失败: %v", sp.Deps.Name, terr))
			continue
		}
		tools = append(tools, normalizeEmptyArgsTool(bt))
		src[sp.Deps.Name] = sp.Source
		entries = append(entries, agentSnapshotEntry("member", sp.Deps.Name, sp.Label, sp.SourceMap, nil, nil, ""))
	}
	return tools, entries, warns
}

// cliMemberSpec 外部 CLI 成员装配规格（REQ-446/M242：与 a2aMemberSpec 同口径——工具轨与
// workflow/transfer 节点轨共用装配判定与执行 deps）。
type cliMemberSpec struct {
	Deps      cliMemberDeps
	Label     string
	Source    string            // src 注册值（cli:{connector_id}）
	SourceMap map[string]string // 快照条目来源（成员名 → cli:{backend}）
}

// assembleCLIMemberSpecs 外部 CLI 成员装配判定（REQ-426/M222 主体，REQ-446/M242 抽规格）：
// 协调者 kind=cli 连接器逐个合成 deps（工具名=连接器实例名，冲突加 -cli 后缀并告警）。
// backend 须为注册表内外部 CLI 型；装配期仅 PATH 文件级轻量探测（无 --version 子进程——
// 注册/测试期已真握手），二进制缺失按未装配告警如实跳过（沙箱模式容器世界自备，不检宿主
// PATH）；task_prefix 角色前缀与 cwd 子进程工作目录随 config；版本自注册探测 JSON（card 字段
// cli-probe 载荷）读出进工具描述。
// REQ-427/M223②③：sandbox_mode=docker 时 CLI 子进程从宿主世界迁入 docker 沙箱——
// 三前置沿 run_command 形态（①docker 可达 ②绑定目录 config.cwd ③审批档 danger/all），
// 任一不满足不装配（沙箱请求=沙箱必要，不静默降级宿主世界）；sandbox_image 必填（镜像
// 须自备目标 CLI 与登录态）；credentials.env 凭据态注入容器/子进程环境（服务端绑定）。
func (a *Assembler) assembleCLIMemberSpecs(ctx context.Context, coord *store.Agent, src map[string]string, execApproval string, sc assembleScope) ([]*cliMemberSpec, []string) {
	var specs []*cliMemberSpec
	var warns []string
	if a.Store == nil {
		return nil, warns
	}
	claimed := map[string]bool{}
	for _, id := range coord.Connectors {
		c, cerr := a.Store.GetConnector(id)
		if cerr != nil || c == nil || c.Kind != store.ConnectorKindCLI {
			continue
		}
		backend, _ := c.Config["backend"].(string)
		if a.Inference == nil {
			warns = append(warns, fmt.Sprintf("CLI 连接器 %s 未装配为外部成员：装配器未接推理后端注册表", c.Name))
			continue
		}
		b := a.Inference.Get(backend)
		if b == nil {
			warns = append(warns, fmt.Sprintf("CLI 连接器 %s 的 backend %q 不是已注册外部后端，未装配为外部成员", c.Name, backend))
			continue
		}
		taskPrefix, _ := c.Config["task_prefix"].(string)
		cwd, _ := c.Config["cwd"].(string)
		injectAuto, _ := c.Config["context_injection"].(string) // REQ-430：auto=委派时注入项目上下文
		env := a.connectorEnv(c)                                // REQ-427③：凭据态 env（明文仅装配栈内存）
		var dockerSpec *inference.DockerRunSpec
		if sandboxMode, _ := c.Config["sandbox_mode"].(string); sandboxMode == "docker" {
			// REQ-427②：三前置闸门（任一不满足不装配，沿 run_command 先例如实告警）
			image, _ := c.Config["sandbox_image"].(string)
			switch {
			case a.DockerProbe == nil || !a.DockerProbe(ctx):
				warns = append(warns, fmt.Sprintf("CLI 外部成员 %s 未装配：sandbox_mode=docker 但 docker 不可达（三前置之沙箱执行世界缺失）", c.Name))
				continue
			case cwd == "":
				warns = append(warns, fmt.Sprintf("CLI 外部成员 %s 未装配：sandbox_mode=docker 但 config.cwd 未配置（三前置之绑定目录缺失）", c.Name))
				continue
			case execApproval != "danger" && execApproval != "all":
				warns = append(warns, fmt.Sprintf("CLI 外部成员 %s 未装配：sandbox_mode=docker 但审批档未启用（danger/all；三前置之审批缺失）", c.Name))
				continue
			case image == "":
				warns = append(warns, fmt.Sprintf("CLI 外部成员 %s 未装配：sandbox_mode=docker 但 config.sandbox_image 未配置（镜像须自备目标 CLI 与登录态）", c.Name))
				continue
			}
			dockerSpec = &inference.DockerRunSpec{Image: image, Cwd: cwd, Env: env}
		} else if pp, ok := b.(inference.PathProber); ok {
			if _, lerr := pp.LookPath(); lerr != nil {
				warns = append(warns, fmt.Sprintf("CLI 外部成员 %s 二进制不可达（%v），未装配——请安装后重试", c.Name, lerr))
				continue
			}
		}
		name := c.Name
		if _, dup := src[name]; dup || claimed[name] {
			name = name + "-cli"
			warns = append(warns, fmt.Sprintf("CLI 外部成员与既有工具重名，工具名改为 %s", name))
		}
		claimed[name] = true
		sandboxLabel := ""
		if dockerSpec != nil {
			sandboxLabel = "docker 沙箱世界（镜像 " + dockerSpec.Image + "）"
		}
		matrix := ""
		if caps := b.Capabilities(); caps.Chat || caps.Stream {
			matrix = profileMatrixSummary(caps)
		}
		specs = append(specs, &cliMemberSpec{
			Deps: cliMemberDeps{
				Name: name, Backend: backend, Version: cliProbeVersion(c.CardJSON), TaskPrefix: taskPrefix,
				SandboxLabel: sandboxLabel, Matrix: matrix,
				Run: func(ctx context.Context, task string) (string, int, error) {
					if injectAuto == "auto" && sc.ExtContext != nil {
						if pre := sc.ExtContext(ctx, task); pre != "" {
							task = pre + "\n\n# 任务\n" + task
						}
					}
					if p := strings.TrimSpace(taskPrefix); p != "" {
						task = p + "\n\n" + task
					}
					// REQ-428/M224：CLI stream-json 过程转译 external.audit run_event（沿 REQ-206 S3 先例）
					hook := func(protoEvent, summary string) {
						tool.EmitEvent(ctx, "external.audit", map[string]any{
							"source": "cli_member", "member": name, "channel": "cli", "backend": backend,
							"proto_event": protoEvent, "summary": truncateRunes(summary, 200),
						})
					}
					if dockerSpec != nil {
						spec := *dockerSpec
						spec.Hook = hook
						return inference.CLIMemberRunInDocker(ctx, b, &inference.RunRequest{Prompt: task}, spec)
					}
					return inference.CLIMemberRunWithAudit(ctx, b, &inference.RunRequest{Prompt: task, Cwd: cwd, Env: env}, hook)
				},
			},
			Label:     "CLI 外部智能体（" + backend + "）",
			Source:    "cli:" + c.ID,
			SourceMap: map[string]string{name: "cli:" + backend},
		})
	}
	return specs, warns
}

// assembleCLIMembers 外部 CLI 成员装配（工具轨，agent_as_tool 消费）：规格 → 委派工具。
func (a *Assembler) assembleCLIMembers(ctx context.Context, coord *store.Agent, src map[string]string, execApproval string, sc assembleScope) ([]einotool.BaseTool, []map[string]any, []string) {
	var tools []einotool.BaseTool
	var entries []map[string]any
	specs, warns := a.assembleCLIMemberSpecs(ctx, coord, src, execApproval, sc)
	for _, sp := range specs {
		bt, terr := newCLIMemberTool(sp.Deps)
		if terr != nil {
			warns = append(warns, fmt.Sprintf("CLI 外部成员 %s 工具构建失败: %v", sp.Deps.Name, terr))
			continue
		}
		tools = append(tools, normalizeEmptyArgsTool(bt))
		src[sp.Deps.Name] = sp.Source
		entries = append(entries, agentSnapshotEntry("member", sp.Deps.Name, sp.Label, sp.SourceMap, nil, nil, ""))
	}
	return tools, entries, warns
}

// assembleExternalMemberAgents 外部成员 adk.Agent 装配（REQ-446/M242：workflow 节点与 transfer
// 转移目标轨消费）——与工具轨共用 specs（装配判定/执行 deps 单源），adk.Agent 适配见
// external_member_agent.go。entryRole 由调用方给（workflow=node / transfer=member）。
func (a *Assembler) assembleExternalMemberAgents(ctx context.Context, coord *store.Agent, src map[string]string, execApproval string, sc assembleScope, entryRole string) ([]adk.Agent, []map[string]any, []string) {
	var agents []adk.Agent
	var entries []map[string]any
	var warns []string
	a2aSpecs, a2aWarns := a.assembleA2AMemberSpecs(ctx, coord, src, sc)
	warns = append(warns, a2aWarns...)
	for _, sp := range a2aSpecs {
		agents = append(agents, newA2AMemberAgent(sp.Deps))
		src[sp.Deps.Name] = sp.Source
		entries = append(entries, agentSnapshotEntry(entryRole, sp.Deps.Name, sp.Label, sp.SourceMap, nil, nil, ""))
	}
	cliSpecs, cliWarns := a.assembleCLIMemberSpecs(ctx, coord, src, execApproval, sc)
	warns = append(warns, cliWarns...)
	for _, sp := range cliSpecs {
		agents = append(agents, newCLIMemberAgent(sp.Deps))
		src[sp.Deps.Name] = sp.Source
		entries = append(entries, agentSnapshotEntry(entryRole, sp.Deps.Name, sp.Label, sp.SourceMap, nil, nil, ""))
	}
	return agents, entries, warns
}

// externalMemberApproval 外部成员治理档解析（REQ-427①同款：对话级覆盖 > Agent 级）——
// CLI docker 沙箱三前置闸与审批包装共用一解析（REQ-446：workflow/transfer 轨同款取值）。
func externalMemberApproval(coord *store.Agent, sc assembleScope) string {
	if sc.ToolApprovalOverride == "on" {
		return "all"
	} else if sc.ToolApprovalOverride == "off" {
		return ""
	}
	return coord.ToolApproval
}

// approveExternalMembers REQ-427/M223①：外部成员委派工具（CLI/A2A）审批包装——委派=外发
// 副作用，danger/all 档均审（不在 IsDangerousTool 名单也必审；豁免清单/超时沿 ApprovalPolicy；
// 内部成员 AgentTool 维持豁免——协作编排非外部副作用，沿 stepApprovalWrap 注释口径）。
// src 为装配来源表（工具名 → cli:{id}/a2a:{id}/agent:{id}/builtin:…），外部成员按前缀判定。
// 审计半边已通用覆盖：tool.call/tool.result 随 SourceOf=cli:{id}/a2a:{id} 落 run_event。
func (a *Assembler) approveExternalMembers(ctx context.Context, ag *store.Agent, approval string, src map[string]string, tools []einotool.BaseTool) []string {
	var warns []string
	if approval != "all" && approval != "danger" {
		return warns
	}
	extNames := map[string]bool{}
	for n, source := range src {
		if strings.HasPrefix(source, "cli:") || strings.HasPrefix(source, "a2a:") {
			extNames[n] = true
		}
	}
	if len(extNames) == 0 {
		return warns
	}
	policy := &tool.ApprovalPolicy{ExemptTools: ag.ApprovalExempt, TimeoutHours: ag.ApprovalTimeoutHours}
	wrapped := 0
	for i, bt := range tools {
		ti, ierr := bt.Info(ctx)
		if ierr != nil || ti == nil || !extNames[ti.Name] {
			continue
		}
		if w, ok := tool.NewApprovalTool(bt, ti.Name, policy); ok {
			tools[i] = w
			wrapped++
		}
	}
	if wrapped > 0 {
		warns = append(warns, fmt.Sprintf("外部成员治理（REQ-427）：外部成员委派纳入审批档 %q——%d 件外部成员工具（CLI/A2A）调用前需人工批准（豁免 %d 项）", approval, wrapped, len(ag.ApprovalExempt)))
	}
	return warns
}

// connectorEnv 连接器凭据中的环境变量注入态（REQ-427③：credentials.env 明文仅调用栈内存，
// 注入 CLI 子进程/沙箱容器环境——不进 LLM 上下文不进工具参数，沿 mcpHeaders 同口径）。
func (a *Assembler) connectorEnv(c *store.Connector) map[string]string {
	if a.Box == nil || len(c.CredentialsEncrypted) == 0 {
		return nil
	}
	plain, err := a.Box.Decrypt(c.CredentialsEncrypted)
	if err != nil {
		return nil
	}
	var creds struct {
		Env map[string]string `json:"env"`
	}
	if json.Unmarshal([]byte(plain), &creds) != nil {
		return nil
	}
	return creds.Env
}

// assembleWorkflow 工作流编排兑现（REQ-205/M40，38 号 D 阶段）：workflow_mode
// sequential/parallel/loop 以 Eino ADK 官方工作流原语装配（adk.NewSequentialAgent/
// ParallelAgent/LoopAgent，transfer 基座全上下文共享）——确定性编排，无协调者 LLM 路由。
// 口径复核（立项条款）：44 号「官方 NOT RECOMMENDED」在 eino v0.9.19 仍成立
// （adk/workflow.go 三构造器注释原文推荐 ChatModelAgent+AgentTool）——本兑现如实保留
// 官方注记（快照 Warning+前端提示），agent_as_tool 仍为推荐默认（Q-4 不变）；
// 工作流价值定位=确定性顺序/并行/循环拓扑（LG-7 理解确定性编排）。
// 成员即节点（项目成员序）；loop 迭代上限固定 3（防无限循环，快照告警注明）。
// REQ-446/M242：外部成员（协调者连接器 cli/a2a）按连接器序确定性追加为工作流节点
// （混合编排全轨；外部节点=externalMemberAgent 适配，执行与工具轨同一 invoke 外壳）。
func (a *Assembler) assembleWorkflow(ctx context.Context, mode string, coord *store.Agent, members []*store.Agent, warns []string, sc assembleScope) (*BuildResult, error) {
	insts := make([]adk.Agent, 0, len(members))
	nodeNames := make([]string, 0, len(members))
	entries := make([]map[string]any, 0, len(members)+1)
	src := map[string]string{}
	allWarns := append(append([]string{}, warns...),
		fmt.Sprintf("工作流模式 %q：官方注记 NOT RECOMMENDED（transfer 全上下文共享，经验上未证优于 AgentTool 组合）——本模式定位确定性编排（LG-7），推荐默认仍为 agent_as_tool", mode))
	if mode == "loop" {
		allWarns = append(allWarns, "loop 迭代上限固定 3（防无限循环）")
	}
	loaded := []*store.Skill{}
	for _, m := range members {
		if err := requireAgentToolFields(m); err != nil {
			return nil, err
		}
		mb, berr := a.buildOne(ctx, m, sc)
		if berr != nil {
			return nil, fmt.Errorf("build workflow node %q: %w", m.Name, berr)
		}
		insts = append(insts, mb.Inst)
		nodeNames = append(nodeNames, m.Name)
		entries = append(entries, agentSnapshotEntry("node", m.Name, mb.Meta.ModelLabel, mb.Meta.SourceOf, mb.Meta.LoadedSkills, a.mcpSnapshotOf(m), mb.Meta.Instruction))
		src[m.Name] = "agent:" + m.ID // 节点名入来源表（外部成员重名判定基准，与 agent_as_tool 同口径）
		for k, v := range mb.Meta.SourceOf {
			if _, dup := src[k]; !dup {
				src[k] = v
			}
		}
		allWarns = append(allWarns, mb.Meta.Warnings...)
		loaded = appendLoadedSkills(loaded, mb.Meta.LoadedSkills)
	}
	// REQ-446/M242：外部成员节点——协调者连接器 cli/a2a 按连接器序确定性追加在本地成员后
	//（工作流无 LLM 路由，节点序即执行序；外部节点无审批面——审批档仅覆盖 agent_as_tool 轨，
	// 告警如实注；CLI docker 沙箱三前置闸照常生效）
	extAgents, extEntries, extWarns := a.assembleExternalMemberAgents(ctx, coord, src, externalMemberApproval(coord, sc), sc, "node")
	allWarns = append(allWarns, extWarns...)
	for _, ag := range extAgents {
		name := ag.Name(ctx)
		insts = append(insts, ag)
		nodeNames = append(nodeNames, name)
	}
	entries = append(entries, extEntries...)
	if len(extAgents) > 0 {
		allWarns = append(allWarns, fmt.Sprintf("工作流接入外部成员节点 %d 个（cli/a2a，连接器序，排在本地成员后；外部节点无审批面）", len(extAgents)))
	}
	var wf adk.ResumableAgent
	var err error
	switch mode {
	case "sequential":
		wf, err = adk.NewSequentialAgent(ctx, &adk.SequentialAgentConfig{Name: "workflow_sequential", Description: "按成员顺序执行的工作流", SubAgents: insts})
	case "parallel":
		wf, err = adk.NewParallelAgent(ctx, &adk.ParallelAgentConfig{Name: "workflow_parallel", Description: "成员并行执行的工作流", SubAgents: insts})
	case "loop":
		wf, err = adk.NewLoopAgent(ctx, &adk.LoopAgentConfig{Name: "workflow_loop", Description: "成员循环执行的工作流", SubAgents: insts, MaxIterations: 3})
	default:
		return nil, fmt.Errorf("不支持的工作流模式 %q", mode)
	}
	if err != nil {
		return nil, fmt.Errorf("build workflow agent: %w", err)
	}
	entries = append(entries, map[string]any{"role": "workflow", "mode": mode, "nodes": nodeNames})
	runner := adk.NewRunner(ctx, adk.RunnerConfig{Agent: wf, EnableStreaming: true, CheckPointStore: a.CheckPoints})
	return &BuildResult{
		Runner: runner, Agent: wf, AgentName: "workflow_" + mode,
		ModelLabel: "workflow(" + mode + ")", ConnID: "",
		SourceOf: src, Warnings: allWarns, LoadedSkills: loaded,
		MaxIteration: 0,
		Snapshot:     snapshotOf("workflow_"+mode, entries),
		Workflow:     &WorkflowMeta{Mode: mode, Nodes: nodeNames},
	}, nil
}

// assemblePlanExecute 计划执行工作流模板（REQ-455/M251，workflow_mode=plan_execute）：
// adk prebuilt planexecute 三角色——计划器产结构化任务清单（协调者模型，工具调用式结构化输出）→
// 执行器逐项执行（首个成员模型+工具面）→ 重规划器评估进度（完成或修订计划），
// execute-replan 循环上限 10（预置默认，防无限循环）。
// 语义映射：协调者=计划器/重规划器（纯规划角色），首个成员=执行器。
// 诚实边界=协调者 instruction 不进预置 planner/replanner prompt（预置角色自带提示词——
// 角色专业化提示词随装配快照告警注记）；成员仅首个参与（其余成员暂不消费——告警注记）。
func (a *Assembler) assemblePlanExecute(ctx context.Context, coord *store.Agent, exec *store.Agent, warns []string, sc assembleScope) (*BuildResult, error) {
	cm, label, connID, err := a.buildModel(ctx, coord)
	if err != nil {
		return nil, fmt.Errorf("build plan_execute planner model: %w", err)
	}
	tcm, ok := cm.(model.ToolCallingChatModel)
	if !ok {
		return nil, fmt.Errorf("plan_execute 模式要求协调者模型支持工具调用协议（结构化计划输出依赖），当前连接协议不支持")
	}
	planner, err := planexecute.NewPlanner(ctx, &planexecute.PlannerConfig{ToolCallingChatModel: tcm})
	if err != nil {
		return nil, fmt.Errorf("build planner: %w", err)
	}
	replanner, err := planexecute.NewReplanner(ctx, &planexecute.ReplannerConfig{ChatModel: tcm})
	if err != nil {
		return nil, fmt.Errorf("build replanner: %w", err)
	}
	// 执行器=首个成员：模型+工具面（成员 instruction 不进预置执行器 prompt——其输入由
	// 计划+已执行步骤组装，诚实告警；工具面/审批/连接器全量生效）
	em, execLabel, _, err := a.buildModel(ctx, exec)
	if err != nil {
		return nil, fmt.Errorf("build plan_execute executor model: %w", err)
	}
	etb, err := a.assembleTools(ctx, exec, sc)
	if err != nil {
		return nil, fmt.Errorf("compose executor tools: %w", err)
	}
	executor, err := planexecute.NewExecutor(ctx, &planexecute.ExecutorConfig{
		Model: em,
		ToolsConfig: adk.ToolsConfig{
			ToolsNodeConfig: compose.ToolsNodeConfig{
				Tools: etb.Tools,
				// REQ-628-3f9a/M436①：未知工具名回执回喂（与 newChatModelAgent 同口径）
				UnknownToolsHandler: unknownToolHandler(ctx, etb.Tools),
			},
			EmitInternalEvents: true,
		},
		MaxIterations: normalizeMaxIter(exec.MaxIteration),
	})
	if err != nil {
		return nil, fmt.Errorf("build executor: %w", err)
	}
	wf, err := planexecute.New(ctx, &planexecute.Config{Planner: planner, Executor: executor, Replanner: replanner})
	if err != nil {
		return nil, fmt.Errorf("build plan_execute agent: %w", err)
	}
	allWarns := append(append([]string{}, warns...),
		fmt.Sprintf("工作流模式 plan_execute：协调者=计划器/重规划器（%s），首个成员=执行器（%s，模型+工具面生效）；execute-replan 循环上限 10；协调者/成员 instruction 不进预置角色提示词", label+"@"+coordNameOf(coord), execLabel))
	if coord.Instruction != "" {
		allWarns = append(allWarns, "计划器/重规划器为预置角色（自带提示词），协调者系统提示词不参与本轮编排")
	}
	entries := []map[string]any{
		agentSnapshotEntry("planner_replanner", coord.Name, label, nil, nil, a.mcpSnapshotOf(coord), coord.Instruction),
		agentSnapshotEntry("executor", exec.Name, execLabel, etb.SourceOf, etb.LoadedSkills, a.mcpSnapshotOf(exec), exec.Instruction),
		map[string]any{"role": "workflow", "mode": "plan_execute", "nodes": []string{"planner:" + coord.Name, "executor:" + exec.Name}},
	}
	src := map[string]string{coord.Name: "agent:" + coord.ID, exec.Name: "agent:" + exec.ID}
	loaded := appendLoadedSkills(nil, etb.LoadedSkills)
	runner := adk.NewRunner(ctx, adk.RunnerConfig{Agent: wf, EnableStreaming: true, CheckPointStore: a.CheckPoints})
	return &BuildResult{
		Runner: runner, AgentName: "workflow_plan_execute",
		ModelLabel: "workflow(plan_execute)", ConnID: connID,
		SourceOf: src, Warnings: allWarns, LoadedSkills: loaded,
		MaxIteration: 0,
		Snapshot:     snapshotOf("workflow_plan_execute", entries),
		Workflow:     &WorkflowMeta{Mode: "plan_execute", Nodes: []string{"planner:" + coord.Name, "executor:" + exec.Name}},
	}, nil
}

// coordNameOf 协调者名（快照告警文案用；nil 安全）。
func coordNameOf(ag *store.Agent) string {
	if ag == nil {
		return ""
	}
	return ag.Name
}

// assembleTransfer 协调者把控制权转移给成员（ADK SetSubAgents，对照路径）。
func (a *Assembler) assembleTransfer(ctx context.Context, coord *store.Agent, subs []*store.Agent, warns []string, sc assembleScope) (*BuildResult, error) {
	cm, label, connID, err := a.buildModel(ctx, coord)
	if err != nil {
		return nil, fmt.Errorf("build coordinator: %w", err)
	}
	tbc, err := a.assembleTools(ctx, coord, sc)
	if err != nil {
		return nil, fmt.Errorf("compose coordinator tools: %w", err)
	}
	src := copySourceOf(tbc.SourceOf)
	allWarns := append(append([]string{}, tbc.Warnings...), warns...)
	loaded := appendLoadedSkills(nil, tbc.LoadedSkills)

	entries := make([]map[string]any, 0, len(subs)+1)
	sc.ToolNames = tbc.SourceOf // REQ-665：基础提示词条件纪律段依据
	coordInstruction := a.composeInstructionWithScope(coord, sc)
	inst, err := newChatModelAgent(ctx, coord.Name, coord.Description, coordInstruction, coord.MaxIteration, cm, tbc.Tools, a.buildModelFailover(ctx, coord), a.summarizeTriggerTokens(ctx, coord))
	if err != nil {
		return nil, err
	}
	subAgents := make([]adk.Agent, 0, len(subs))
	for _, s := range subs {
		sb, berr := a.buildOne(ctx, s, sc)
		if berr != nil {
			return nil, fmt.Errorf("build member %q: %w", s.Name, berr)
		}
		subAgents = append(subAgents, sb.Inst)
		entries = append(entries, agentSnapshotEntry("member", s.Name, sb.Meta.ModelLabel, sb.Meta.SourceOf, sb.Meta.LoadedSkills, a.mcpSnapshotOf(s), sb.Meta.Instruction))
		src[s.Name] = "agent:" + s.ID // 成员名入来源表（外部成员重名判定基准，与 agent_as_tool 同口径）
		for k, v := range sb.Meta.SourceOf {
			if _, dup := src[k]; !dup {
				src[k] = v
			}
		}
		allWarns = append(allWarns, sb.Meta.Warnings...)
		loaded = appendLoadedSkills(loaded, sb.Meta.LoadedSkills)
	}
	// REQ-446/M242：外部成员转移目标——协调者连接器 cli/a2a 进 SetSubAgents 转移面（混合编排
	// 全轨；外部成员无审批面——审批档仅覆盖 agent_as_tool 轨，告警如实注；CLI docker 沙箱
	// 三前置闸照常生效）
	extAgents, extEntries, extWarns := a.assembleExternalMemberAgents(ctx, coord, src, externalMemberApproval(coord, sc), sc, "member")
	subAgents = append(subAgents, extAgents...)
	entries = append(entries, extEntries...)
	allWarns = append(allWarns, extWarns...)
	if len(extAgents) > 0 {
		allWarns = append(allWarns, fmt.Sprintf("transfer 轨接入外部成员 %d 个（cli/a2a；外部成员无审批面）", len(extAgents)))
	}
	root, err := adk.SetSubAgents(ctx, inst, subAgents)
	if err != nil {
		return nil, fmt.Errorf("set sub agents: %w", err)
	}
	entries = append(entries, agentSnapshotEntry("coordinator", coord.Name, label, tbc.SourceOf, tbc.LoadedSkills, a.mcpSnapshotOf(coord), coordInstruction))
	runner := adk.NewRunner(ctx, adk.RunnerConfig{Agent: root, EnableStreaming: true, CheckPointStore: a.CheckPoints})
	return &BuildResult{
		Runner: runner, AgentName: coord.Name,
		ModelLabel: label, ConnID: connID,
		SourceOf: src, Warnings: allWarns, LoadedSkills: loaded,
		MaxIteration:    normalizeMaxIter(coord.MaxIteration), // REQ-311 A4：协调者生效迭代上限
		OntoUnavailable: tbc.OntoIssue,
		Snapshot:        snapshotOf("transfer", entries),
	}, nil
}

// buildOne 装配单个 Agent 实例：模型解析（显式>默认，M3）→ 工具合并（§6.8/§6.12/§6.11）→ ChatModelAgent。
func (a *Assembler) buildOne(ctx context.Context, ag *store.Agent, sc assembleScope) (*agentBuild, error) {
	cm, label, connID, err := a.buildModel(ctx, ag)
	if err != nil {
		return nil, err
	}
	tb, err := a.assembleTools(ctx, ag, sc)
	if err != nil {
		return nil, err
	}
	// M8 §6.10-3：guide 注入——装配时取运行方案指引拼进 Agent 指引（失败并入降级；REQ-619 多选逐方案分段）
	sc.ToolNames = tb.SourceOf // REQ-665：基础提示词条件纪律段依据
	instruction := a.composeInstructionWithScope(ag, sc)
	// REQ-642-c3b2/M450-c3b2：分层编排器——顶层任务（parent_id 空）的绑定会话挂编排器工具族
	// （plan_propose/subtask_create/subtask_list/deliverable_read）＋编排简报（计划进度/当前阶段/
	// 只编排不干活纪律）。子任务会话与普通会话不挂载。
	// REQ-654/656：简报按节点状态列进度并带可指派成员清单（装配期组装）。
	if sc.Task != nil && sc.Task.ParentID == "" {
		ot := orchestratorTools(OrchestratorToolDeps{Store: a.Store, TaskID: sc.Task.ID, ConvID: sc.ConversationID, OnPlanNodesAdded: a.OnPlanNodesAdded})
		for _, t := range ot {
			if ti, ierr := t.Info(ctx); ierr == nil && ti != nil && ti.Name != "" {
				tb.SourceOf[ti.Name] = "builtin:orchestrator"
			}
			tb.Tools = append(tb.Tools, t)
		}
		roster := a.planRosterSection(sc.Task.EngineeringID)
		if plan, _ := store.ParseStagePlan(sc.Task.Plan); plan != nil {
			instruction += orchestratorBriefing(sc.Task, plan, a.planNodesOf(sc.Task), roster)
		} else {
			instruction += orchestratorProtocolBriefing(sc.Task, roster)
		}
		tb.Warnings = append(tb.Warnings, "已装配分层编排器工具族（plan_propose/subtask_create/subtask_list/deliverable_read）——只编排不干活，路线图提交后收束")
	}
	if len(sc.Mounts) > 0 && a.Ontology != nil {
		for _, m := range sc.Mounts {
			guide, gerr := a.Ontology.FetchGuide(ctx, m, "")
			if gerr != nil {
				if tb.OntoIssue == nil {
					tb.OntoIssue = &ontology.Issue{ProfileID: m, Reason: gerr.Error()}
				}
				continue
			}
			if guide != "" {
				instruction += "\n\n# 本体运行方案指引（runtime_profile: " + m + "）\n" + guide
			}
		}
	}
	inst, err := newChatModelAgent(ctx, ag.Name, ag.Description, instruction, ag.MaxIteration, cm, tb.Tools, a.buildModelFailover(ctx, ag), a.summarizeTriggerTokens(ctx, ag))
	if err != nil {
		return nil, err
	}
	return &agentBuild{
		Inst: inst,
		Meta: &agentMeta{
			ModelLabel:      label,
			ConnID:          connID,
			Instruction:     instruction,
			SourceOf:        tb.SourceOf,
			Warnings:        tb.Warnings,
			LoadedSkills:    tb.LoadedSkills,
			OntoUnavailable: tb.OntoIssue,
		},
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

// IsSelfA2AEndpoint REQ-624/M470：判断 URL 是否指向本平台 A2A 面（环回主机 + 端口为本平台
// 监听端口 + 路径以 /api/a2a/ 开头）——与 isSelfMCPEndpoint 对称（MCP 侧 REQ-131 先例）。
// 防 agent→本平台→agent 循环递归（外部成员委派回环）；/api/a2a/ 子路径全算自引用
// （本平台 A2A 面无插件子路径形态）。非环回主机/非本平台端口不误杀（真机 A2A_AGENT_BASE_URL 形态）。
func IsSelfA2AEndpoint(raw string) bool {
	u := strings.TrimSpace(raw)
	rest := u
	if i := strings.Index(rest, "://"); i >= 0 {
		rest = rest[i+3:]
	}
	path := "/"
	if j := strings.Index(rest, "/"); j >= 0 {
		path = rest[j:]
	}
	if !strings.HasPrefix(strings.TrimRight(path, "/"), "/api/a2a") {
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

// composeInstruction 技能注入后的最终系统提示词（§6.12；无 Composer/无技能时即原指令）。
func (a *Assembler) composeInstruction(ag *store.Agent) string {
	if a.Composer == nil {
		return ag.Instruction
	}
	return a.Composer.ComposeInstruction(ag)
}

// onchatDiscipline REQ-360/M161：对话建本体内置纪律段（92 号附录 A 六条 + 防误触发两条，
// 03 §2.54 A——引导段从「用户手工粘贴」退役为系统内置）。能力开关 on 时随装配注入；
// 段头「# 对话建本体纪律（OntoChat）」为固定文案，instructionSegments 按此切分标注 source=onchat。
func onchatDiscipline(ag *store.Agent) string {
	if ag == nil || ag.OnchatMode == "" {
		return ""
	}
	mode := "guided=分步访谈（story 起，推荐）"
	if ag.OnchatMode != "guided" {
		mode = ag.OnchatMode + "=快速模式（cq 起）"
	}
	return "\n\n# 对话建本体纪律（OntoChat）\n" +
		"你具备本体构建专项能力（ontochat_* 工具组，对接本体构建平面）。执行纪律：\n" +
		"1. 防误触发：开始前必须确认对方确有构建意图与领域主题；对方仅在咨询本体概念或平台用法时，不得拉起构建会话。\n" +
		"2. 接到「建本体/建知识结构」类请求：用 ontochat_start 建会话（mode 缺省 " + mode + "），按返回引导卡开场，一次只问一个问题。\n" +
		"3. CQ 候选必须列号呈现（CQ-1、CQ-2…），逐条等用户确认/修改/删除，不得自行取舍后直接推进。\n" +
		"4. 草稿生成后，向用户完整转述质量报告三维分与主要结构（概念/关系/实例数量与层级要点）。\n" +
		"5. ontochat_save 前必须：展示入库内容清单 → 明确询问「确认入库吗」→ 得到肯定答复才可调用（confirm_note 必填）；入库失败时逐条转述门禁明细，不得隐瞒或淡化。\n" +
		"6. 用户随时可跳出引导模板自由表达，你跟随用户节奏，但上述确认纪律不因自由对话豁免。\n" +
		"7. 工具返回错误（如构建平面不可达）时如实转述错误信息与建议操作，不得编造结果；会话搁置为合法终态，不引导删除。"
}

// ontoOpsDiscipline REQ-366/M164：本体操作工具内置纪律段（能力开关 onto_ops on 时随装配注入）。
// 段头「# 本体操作纪律（OntoOps）」为固定文案，instructionSegments 按此切分标注 source=onto_ops。
func ontoOpsDiscipline(ag *store.Agent) string {
	if ag == nil || !ag.OntoOps {
		return ""
	}
	return "\n\n# 本体操作纪律（OntoOps）\n" +
		"你具备本体操作专项能力（spec_* / cq_benchmark_* 工具组，操作本体构建平面资产）。执行纪律：\n" +
		"1. 查询运行引擎用 get_concept/list_instances/sparql_query；修改资产用 spec_* 工具（读编辑态 spec，不是运行引擎图）。\n" +
		"2. 修改前先 spec_get 了解现状；upsert 按名定位（不存在则新增、已存在只更新传入字段），删除被引用元素会被校验拒绝——按回喂的 path 定位明细逐条处理，不得隐瞒。\n" +
		"3. 所有写操作经版本门禁与校验管线（若遇版本冲突 SPEC_VERSION_CONFLICT，重新发起即可基于最新版本重读再改）；写类操作会触发审批，等待期间不得重复调用。\n" +
		"4. spec_validate/spec_quality_check 用于保存前自检；错误定位（path 如 concepts[2].parents[0]）如实转述给用户。\n" +
		"5. cq_benchmark_run 报告三率如实转述：跨域本体 gold 对齐低是预期信号不是缺陷；等待超时用返回的 job_id 续查，不得编造评测结果。\n" +
		"6. 工具返回错误（如构建平面不可达）时如实转述，不得编造保存成功。"
}

// composeInstructionWithScope 技能注入 + 项目本地目录说明（REQ-101/102）。
// 项目会话且绑定 local_dir 时，告知模型可通过 list_files/read_file/save_file 访问目录内文件，
// 并给出绑定目录的绝对路径（与工具根解析同一归一化规则）。
func (a *Assembler) composeInstructionWithScope(ag *store.Agent, sc assembleScope) string {
	inst := a.composeInstruction(ag)
	// REQ-632-98e1/M440：基础 harness 提示词前置（agent.use_base_prompt 默认开）+ AGENTS.md 链
	// （绑定目录内 AGENTS.md，65536 字节预算）——用户指令逐字保留其后；REQ-665 条件纪律段
	// 依据 sc.ToolNames（装配路径回填）
	inst = applyBasePromptAndAgentsMD(ag, inst, a.resolveWorkRoot(sc, ag), sc.ToolNames)
	// REQ-360/M161：对话建本体能力开关 on 时注入内置纪律段（source=onchat，单 Agent/协调者/成员三路径共用）
	inst += onchatDiscipline(ag)
	// REQ-366/M164：本体操作能力开关 on 时注入内置纪律段（source=onto_ops，三路径共用）
	inst += ontoOpsDiscipline(ag)
	// REQ-637-6740/M445：任务简报段＋任务工作目录说明（任务绑定会话才有；透镜来源 task_brief/task_workdir）
	// REQ-655-8c1b：子任务简报附上游交付摘要
	if sc.Task != nil {
		inst += taskBrief(sc.Task, sc.Upstream)
	}
	if sc.TaskWorkDir != "" {
		inst += "\n\n# 任务工作目录\n" +
			"本任务已指定工作目录：" + sc.TaskWorkDir + "\n" +
			"- read_file / write_file / edit_file / grep / glob 的根目录即该目录；\n" +
			"- 路径为该目录下的相对路径，不要访问该目录之外的文件。"
	}
	if sc.ProjectID == "" || a.FilesRoot == "" || a.Store == nil {
		return inst
	}
	p, err := a.Store.GetProject(sc.ProjectID)
	if err != nil || p == nil || p.LocalDir == "" {
		return inst
	}
	dir := fsutil.NormalizeDir(p.LocalDir)
	if !fsutil.IsAbsDir(dir) {
		return inst
	}
	return inst + "\n\n# 项目本地目录\n" +
		"本项目已绑定本地目录：" + dir + "\n" +
		"- list_files：列出目录（或子目录）下的文件与子目录；\n" +
		"- read_file：读取目录内文本文件内容（≤1MB）；\n" +
		"- save_file：把生成内容保存为目录内文件。\n" +
		"所有路径均为该目录下的相对路径，不要访问该目录之外的文件。"
}

// appendLoadedSkills 合并去重（多 Agent 协作时 skill.loaded 汇总）。
func appendLoadedSkills(dst, add []*store.Skill) []*store.Skill {
	seen := map[string]bool{}
	for _, sk := range dst {
		seen[sk.ID] = true
	}
	for _, sk := range add {
		if !seen[sk.ID] {
			seen[sk.ID] = true
			dst = append(dst, sk)
		}
	}
	return dst
}

// agentBuild 单个 Agent 装配产物（可独立运行，也可并入协作结构）。
type agentBuild struct {
	Inst adk.Agent
	Meta *agentMeta
}

// agentMeta 单 Agent 元信息。
type agentMeta struct {
	ModelLabel      string
	ConnID          string
	Instruction     string // REQ-117：最终系统提示词（技能/guide/约束注入后），调试档随装配快照透出
	SourceOf        map[string]string
	Warnings        []string
	LoadedSkills    []*store.Skill
	OntoUnavailable *ontology.Issue // M8：本体挂载降级（首个 Agent 的失败即代表整体降级）
}

// newChatModelAgent 构造 ADK ChatModelAgent（统一 ToolsConfig / EmitInternalEvents）。
// REQ-452/M248：全装配点统一挂模型调用重试（幂等白名单+指数退避）与可选故障转移
// （mfc 非 nil 时启用——buildModelFailover 按 agent 备援清单构造）。
// REQ-454/M250：全装配点统一挂 patchtoolcalls 中间件——恢复链路（interrupt resume/崩溃续跑
// checkpoint）消息历史的悬空 ToolCalls 在下次模型调用前自动补合成结果（文案对齐 A1 unknownResultText），
// 防部分 provider 拒收；健康运行零悬空调用零行为变更。
func newChatModelAgent(ctx context.Context, name, description, instruction string, maxIter int, cm model.BaseChatModel, tools []einotool.BaseTool, mfc *adk.ModelFailoverConfig[*schema.Message], summarizeTrigger int) (adk.Agent, error) {
	patch, err := patchtoolcalls.New(ctx, &patchtoolcalls.Config{
		PatchedToolResultGenerator: func(_ context.Context, toolName, toolCallID string, _ *schema.ToolArgument) (*patchtoolcalls.PatchedToolResult, error) {
			return patchedUnknownToolResult(toolName, toolCallID), nil
		},
	})
	if err != nil {
		return nil, fmt.Errorf("create patchtoolcalls middleware: %w", err)
	}
	// REQ-454/M250：patchtoolcalls（悬空调用合成）；REQ-631-2cea/M439③：summarization（run 内
	// 压缩——ContextTokens 触发，0=不挂）。摘要用本模型（REQ-396 低成本连接仅作用于跨 run
	// 持久化层——两层独立，诚实边界）；中间件挂载失败诚实降级（跨 run 压缩仍由 buildRunContext 承载）。
	handlers := []adk.ChatModelAgentMiddleware{patch}
	if summarizeTrigger > 0 {
		if sum, serr := summarization.New(ctx, &summarization.Config{
			Model:   cm,
			Trigger: &summarization.TriggerCondition{ContextTokens: summarizeTrigger},
		}); serr == nil {
			handlers = append(handlers, sum)
		} else {
			_ = fmt.Errorf("summarization middleware unavailable: %v", serr)
		}
	}
	inst, err := adk.NewChatModelAgent(ctx, &adk.ChatModelAgentConfig{
		Name:          name,
		Description:   description,
		Instruction:   instruction, // M9：ComposeInstruction 技能注入后文本
		Model:         cm,
		MaxIterations: normalizeMaxIter(maxIter),
		ToolsConfig: adk.ToolsConfig{
			ToolsNodeConfig: compose.ToolsNodeConfig{
				Tools: tools,
				// REQ-628-3f9a/M436①：未知工具名回执回喂（幻觉工具名不再整 run 失败）
				UnknownToolsHandler: unknownToolHandler(ctx, tools),
			},
			// agent_as_tool / transfer 模式下内层 Agent 事件流出（subagent 事件时间线，M4）
			EmitInternalEvents: true,
		},
		ModelRetryConfig:    modelRetryConfig(),
		ModelFailoverConfig: mfc,
		Handlers:            handlers,
	})
	if err != nil {
		return nil, fmt.Errorf("create adk agent %q: %w", name, err)
	}
	return inst, nil
}

// summarizeTriggerTokens REQ-631-2cea/M439③：run 内压缩触发阈值——standard 档公式同源
// （0=compact/full 或窗口解析失败不挂中间件；full 档 run 内不压缩沿「不限量=存量行为」口径）。
func (a *Assembler) summarizeTriggerTokens(ctx context.Context, ag *store.Agent) int {
	if ag == nil || ag.ContextMode == ContextModeCompact || ag.ContextMode == ContextModeFull {
		return 0
	}
	maxOut := 0
	if ag.MaxTokens != nil && *ag.MaxTokens > 0 {
		maxOut = *ag.MaxTokens
	}
	win, _ := resolveContextWindowFor(a.Store, ag)
	return StandardBudgetTokens(win, maxOut)
}

// patchedUnknownToolResult REQ-454/M250：悬空 ToolCalls 的合成结果——文案对齐 A1
// unknownResultText（结果未知+重试边界纪律），附 patchtoolcalls 溯源尾注。
func patchedUnknownToolResult(toolName, toolCallID string) *patchtoolcalls.PatchedToolResult {
	return &patchtoolcalls.PatchedToolResult{Content: unknownResultText + "（patchtoolcalls 合成，tool=" + toolName + " id=" + toolCallID + "）"}
}

// modelRetryMax 模型调用重试次数（REQ-452/M248；环境变量 MODEL_RETRY_MAX 可调，默认 2，0=关闭）。
func modelRetryMax() int {
	if v := os.Getenv("MODEL_RETRY_MAX"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 && n <= 10 {
			return n
		}
	}
	return 2
}

// modelRetryConfig 模型调用重试配置（REQ-452/M248）：幂等可重试白名单（复用 REQ-202④
// IsIdempotentRetryable，补 429/rate limit）+ 指数退避（eino 默认 100ms 起步上限 10s 带抖动）。
// 诚实边界：流式已产出增量（部分内容可能已下发客户端）不重试——防重复输出；
// 主动停止（ctx 取消）不重试。流正常结束（Err==nil）不重试原样接受。
func modelRetryConfig() *adk.ModelRetryConfig {
	return &adk.ModelRetryConfig{
		MaxRetries: modelRetryMax(),
		ShouldRetry: func(ctx context.Context, rc *adk.RetryContext) *adk.RetryDecision {
			if rc == nil || rc.Err == nil || ctx.Err() != nil {
				return nil
			}
			if !IsIdempotentRetryable(rc.Err) {
				return nil
			}
			if messageHasEmittedContent(rc.OutputMessage) {
				return nil
			}
			return &adk.RetryDecision{Retry: true}
		},
	}
}

// messageHasEmittedContent 判定消息是否已产出可见内容（REQ-452/M248 防重复输出边界）——
// 流式重试/故障转移都会重放请求，已有增量下发的调用不再重放。
func messageHasEmittedContent(m *schema.Message) bool {
	if m == nil {
		return false
	}
	return m.Content != "" || m.ReasoningContent != "" || len(m.ToolCalls) > 0 || len(m.MultiContent) > 0
}

// buildModelFailover agent 级备援模型连接故障转移配置（REQ-452/M248）。
// 主连接持续失败（重试耗尽仍失败）时按备援清单顺序切换（eino 内部先试最近成功连接）；
// 空清单返回 nil（存量零回归）。切换即 run.warning 诚实标注（经 ctx 事件汇，SSE+落库同源）。
// 诚实边界：流式已产出增量不切换（防重复输出）；主动停止不切换；备援连接停用/不可达
// 即终止故障转移并如实报错（不静默跳过——装配期不预解析，失败面收敛在真实切换时点）。
func (a *Assembler) buildModelFailover(ctx context.Context, ag *store.Agent) *adk.ModelFailoverConfig[*schema.Message] {
	if a.Store == nil || len(ag.ModelFailoverConnIDs) == 0 {
		return nil
	}
	ids := ag.ModelFailoverConnIDs
	return &adk.ModelFailoverConfig[*schema.Message]{
		MaxRetries: uint(len(ids)),
		ShouldFailover: func(ctx context.Context, outputMessage *schema.Message, outputErr error) bool {
			if outputErr == nil || ctx.Err() != nil || errors.Is(outputErr, context.Canceled) {
				return false
			}
			return !messageHasEmittedContent(outputMessage)
		},
		GetFailoverModel: func(ctx context.Context, fc *adk.FailoverContext[*schema.Message]) (model.BaseChatModel, []*schema.Message, error) {
			idx := int(fc.FailoverAttempt) - 1
			if idx < 0 || idx >= len(ids) {
				return nil, nil, fmt.Errorf("备援模型连接已用尽（共 %d 个）", len(ids))
			}
			rec, err := a.Store.GetConnectionRecord(ids[idx])
			if err != nil {
				return nil, nil, fmt.Errorf("解析备援模型连接 %s: %w", ids[idx], err)
			}
			if !rec.Conn.Enabled {
				return nil, nil, fmt.Errorf("备援模型连接 %q 已停用，请在「设置-模型管理」启用或更换", rec.Conn.Name)
			}
			apiKey := ""
			if a.Box != nil && len(rec.Encrypted) > 0 {
				if apiKey, err = a.Box.Decrypt(rec.Encrypted); err != nil {
					return nil, nil, fmt.Errorf("decrypt api key: %w", err)
				}
			}
			bcm, err := buildChatModel(ctx, rec.Conn, apiKey, ag.Temperature, ag.MaxTokens)
			if err != nil {
				return nil, nil, err
			}
			// REQ-117：备援连接同走观测包装（level>0 时采集 model.step，身份一致）
			bcm = wrapDebug(bcm, ag.Name, debugFrom(ctx))
			tool.EmitEvent(ctx, "run.warning", map[string]any{
				"message": fmt.Sprintf("模型连接持续失败（%v），已切换备援连接 %s@%s（第 %d/%d 备援）",
					fc.LastErr, rec.Conn.Name, rec.Conn.ModelName, fc.FailoverAttempt, len(ids)),
			})
			return bcm, nil, nil
		},
	}
}

// requireAgentToolFields AgentTool 要求 Name/Description 非空（装配期前置校验，给清晰错误）。
func requireAgentToolFields(ag *store.Agent) error {
	if ag.Name == "" {
		return fmt.Errorf("成员智能体缺少名称，无法作为工具挂载")
	}
	if ag.Description == "" {
		return fmt.Errorf("成员智能体 %q 缺少描述，无法作为工具挂载（供协调者判断何时调用）", ag.Name)
	}
	return nil
}

// buildModel 解析模型连接（Agent 显式指定 > 全局默认 chat 连接）并构造 ChatModel。
func (a *Assembler) buildModel(ctx context.Context, ag *store.Agent) (model.BaseChatModel, string, string, error) {
	var rec *store.ConnectionRecord
	var err error
	if ag.ModelConnID != nil && *ag.ModelConnID != "" {
		rec, err = a.Store.GetConnectionRecord(*ag.ModelConnID)
		if err != nil {
			return nil, "", "", fmt.Errorf("resolve model connection %s: %w", *ag.ModelConnID, err)
		}
	} else {
		def, derr := a.Store.GetDefaultConnection("chat")
		if derr != nil {
			return nil, "", "", derr
		}
		if def == nil {
			return nil, "", "", &ModelNotConfiguredError{}
		}
		rec, err = a.Store.GetConnectionRecord(def.ID)
		if err != nil {
			return nil, "", "", err
		}
	}
	if !rec.Conn.Enabled {
		return nil, "", "", fmt.Errorf("模型连接 %q 已停用，请在「设置-模型连接」启用或更换", rec.Conn.Name)
	}

	apiKey := ""
	if len(rec.Encrypted) > 0 {
		apiKey, err = a.Box.Decrypt(rec.Encrypted)
		if err != nil {
			return nil, "", "", fmt.Errorf("decrypt api key: %w", err)
		}
	}

	// REQ-172：按连接协议构造（openai_compat → OpenAI 兼容通道；anthropic → Messages API 通道）
	cm, err := buildChatModel(ctx, rec.Conn, apiKey, ag.Temperature, ag.MaxTokens)
	if err != nil {
		return nil, "", "", err
	}
	// REQ-117/M17：按观测级别包装（level 0 原样返回），每次 Generate/Stream 采集 model.step
	cm = wrapDebug(cm, ag.Name, debugFrom(ctx))
	return cm, rec.Conn.Name + "@" + rec.Conn.ModelName, rec.Conn.ID, nil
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

// instructionSegments REQ-311 A2：把最终系统提示词按装配来源切分为有序分段（提示词装配透镜）。
// 注入段头为平台自有的固定文案（skill.Composer / composeInstructionWithScope / buildOne
// guide 注入 / REQ-360 onchatDiscipline），按前缀匹配切分；未命中任何段头时退化为单一 base 段。
// 文本=原文切片不加工，chars=rune 数——前端装配卡逐段渲染「来源 · 字数 + 可展开全文」，
// 治「四段拼接哪段来自哪全黑盒」。
func instructionSegments(inst string) []map[string]any {
	type mark struct {
		source string
		idx    int
	}
	marks := make([]mark, 0, 5)
	for _, h := range []struct{ source, head string }{
		{"base_prompt", "\n# 平台执行约定（平台内置 " + basePromptVersion + "）"}, // REQ-632-98e1/M440
		{"agentsmd", "\n# 项目指令（AGENTS.md）"},
		{"skills", "\n# 启用技能（正文按需加载）"},
		{"project_dir", "\n# 项目本地目录"},
		{"task_brief", "\n# 当前任务"},     // REQ-637-6740：任务简报段
		{"task_workdir", "\n# 任务工作目录"}, // REQ-637-6740：任务工作目录说明
		{"ontology_guide", "\n# 本体运行方案指引"},
		{"onchat", "\n# 对话建本体纪律（OntoChat）"},
		{"onto_ops", "\n# 本体操作纪律（OntoOps）"},
	} {
		if i := strings.Index(inst, h.head); i >= 0 {
			marks = append(marks, mark{h.source, i})
		}
	}
	sort.Slice(marks, func(i, j int) bool { return marks[i].idx < marks[j].idx })
	segs := make([]map[string]any, 0, len(marks)+1)
	add := func(source, text string) {
		t := strings.TrimSpace(text)
		if t == "" {
			return
		}
		segs = append(segs, map[string]any{"source": source, "chars": len([]rune(t)), "text": t})
	}
	if len(marks) == 0 {
		add("base", inst)
		return segs
	}
	if marks[0].idx > 0 {
		add("base", inst[:marks[0].idx])
	}
	for i, m := range marks {
		end := len(inst)
		if i+1 < len(marks) {
			end = marks[i+1].idx
		}
		add(m.source, inst[m.idx:end])
	}
	return segs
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

// ModelNotConfiguredError 未配置可用 chat 模型连接。
type ModelNotConfiguredError struct{}

func (e *ModelNotConfiguredError) Error() string {
	return "未配置可用的对话模型连接，请先到「设置-模型连接」添加并启用（可设为默认）"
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

// extContextDecorator REQ-430/M226：外部成员任务装饰闭包——context_injection=auto 且会话有
// 可用源时，把平台项目上下文前置到任务描述（委派单事件仍记录原始任务，装饰只影响外发内容）。
func extContextDecorator(sc assembleScope, injectAuto string) func(ctx context.Context, task string) string {
	if injectAuto != "auto" || sc.ExtContext == nil {
		return nil
	}
	return func(ctx context.Context, task string) string {
		pre := sc.ExtContext(ctx, task)
		if pre == "" {
			return task
		}
		return pre + "\n\n# 任务\n" + task
	}
}
