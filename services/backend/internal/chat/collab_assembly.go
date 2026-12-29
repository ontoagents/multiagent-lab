// Graph 域：项目协作装配——协作形态分发（agent_as_tool/transfer/mention/静态工作流/plan_execute）、
// 成员全量装配（buildOne）、外部成员（A2A/CLI）规格与审批拉齐（REQ-427）、委派上下文三源（REQ-430）。
// REQ-676-ff89/M486-ff89 分域归位：自 assembler.go 语句逐字搬移，零行为变更。
package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/adk/prebuilt/planexecute"
	"github.com/cloudwego/eino/components/model"
	einotool "github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/compose"

	"github.com/ontoagents/ontoagents/backend/internal/a2a"
	"github.com/ontoagents/ontoagents/backend/internal/inference"
	"github.com/ontoagents/ontoagents/backend/internal/ontology"
	"github.com/ontoagents/ontoagents/backend/internal/store"
	"github.com/ontoagents/ontoagents/backend/internal/tool"
)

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
