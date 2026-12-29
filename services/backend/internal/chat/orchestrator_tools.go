package chat

// REQ-642-c3b2/M450-c3b2 编排器五工具（124 号 §4.8）：plan_propose／subtask_create／subtask_list／
// deliverable_read＋ask_human（复用）。只认「计划」这一个结构，不含场景知识；协议纪律单点：
// 只编排不干活、提交后停止。挂载面=顶层任务（parent_id 空）的绑定会话——分层编排的父任务运行；
// 子任务会话与普通会话不挂载。
//
// REQ-654-e9bf/M462-e9bf 任务依赖调度（场景方案 §5.1）：两个出计划的工具收节点标识、依赖与负责人；
// plan_propose 可给后续阶段预填节点，subtask_create 把节点写入计划后交调度器按就绪集落实并启动
// （本工具不再直接建任务行）。
//
// REQ-656-0daf/M464-0daf 编排器成员发现与角色分派（场景方案 §5.3）：两份编排简报带「可指派成员」
// 段（装配期组装），负责人不存在时人话报错走重出路径。角色是智能体的用途——清单里只有智能体与
// 项目，没有写死的角色。

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	einotool "github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/components/tool/utils"

	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// OrchestratorToolDeps 编排器工具依赖（装配期一次注入，运行期只读）。
type OrchestratorToolDeps struct {
	Store  *store.Store
	TaskID string // 父任务 id（绑定会话的 task_id 反解）
	ConvID string // 父任务绑定会话 id（事件落库用）
	// OnPlanNodesAdded REQ-654-e9bf：subtask_create 把节点写入计划后的推进回调（api 接线：调度器
	// 按就绪集落实并启动；nil=只写计划不推进，测试面用）。
	OnPlanNodesAdded func(taskID string)
}

// planSubtaskIn plan_propose／subtask_create 的子任务入参（两工具同形）。
type planSubtaskIn struct {
	Title        string   `json:"title"`
	ID           string   `json:"id,omitempty" jsonschema:"计划内唯一的简短标识（如 design、impl-a）；留空由服务端补"`
	DependsOn    []string `json:"depends_on,omitempty" jsonschema:"依赖的同阶段或更早阶段的子任务 id；留空=第一阶段确认即就绪、其余阶段等上一阶段全部了结"`
	Kind         string   `json:"kind,omitempty"`
	AssigneeType string   `json:"assignee_type,omitempty" jsonschema:"agent|project（团队）；留空按 assignee_id 判为智能体"`
	AssigneeID   string   `json:"assignee_id,omitempty" jsonschema:"负责人 id（取自简报的可指派成员清单）；留空=继承本任务的负责人"`
	Goal         string   `json:"goal"`
	Acceptance   []string `json:"acceptance"`
}

// planNodeOf 工具入参转计划节点。
func planNodeOf(in planSubtaskIn) store.StageSubtask {
	return store.StageSubtask{
		ID: in.ID, Title: in.Title, Kind: in.Kind, AssigneeType: in.AssigneeType, AssigneeID: in.AssigneeID,
		DependsOn: in.DependsOn, Goal: in.Goal, Acceptance: in.Acceptance,
	}
}

// checkPlanAssignees 计划里带负责人的节点须指向存在的智能体或项目（REQ-656：人话报错，编排器修正重出）。
func checkPlanAssignees(st *store.Store, p *store.StagePlan) error {
	for i, stg := range p.Stages {
		for j, sub := range stg.Subtasks {
			if strings.TrimSpace(sub.AssigneeID) == "" {
				continue
			}
			typ := sub.AssigneeType
			if typ == "" {
				typ = store.AssigneeAgent
			}
			if err := st.CheckTaskAssignee(typ, sub.AssigneeID); err != nil {
				return fmt.Errorf("阶段 %d 子任务 %d 的负责人不存在（%s：%s）——负责人取自简报的可指派成员清单，留空则继承本任务负责人",
					i+1, j+1, typ, sub.AssigneeID)
			}
		}
	}
	return nil
}

// orchestratorTools 编排器工具族（plan 尚未确认时全量挂载；路线图确认后按需挂 subtask_create）。
func orchestratorTools(deps OrchestratorToolDeps) []einotool.BaseTool {
	tools := []einotool.BaseTool{}
	// 1) plan_propose
	if tp, err := utils.InferTool("plan_propose",
		"提交分层路线图（结构化计划）。机制校验：阶段≤8、单阶段子任务≤8、每个子任务 goal 与 acceptance 非空、gate∈{confirm,auto}、子任务 id 计划内唯一、depends_on 只引用同阶段或更早阶段的子任务且不成环、负责人须在可指派成员清单内。不合规会被退回——重新出一次；仍不合规将降级为不拆分。提交成功后本轮应直接收束（等待用户确认路线图）。",
		func(ctx context.Context, in struct {
			Complexity string `json:"complexity" jsonschema:"复杂度：high|medium|low"`
			SkillID    string `json:"skill_id,omitempty" jsonschema:"参照的工作流技能 id（按技能描述匹配或任务指定；无=留空）"`
			Split      bool   `json:"split" jsonschema:"是否拆分（低复杂度=false，单层执行）"`
			Stages     []struct {
				Name     string          `json:"name"`
				Gate     string          `json:"gate" jsonschema:"confirm|auto"`
				Subtasks []planSubtaskIn `json:"subtasks,omitempty"`
			} `json:"stages"`
		}) (struct {
			Error   string `json:"error,omitempty"`
			Receipt string `json:"receipt,omitempty"`
		}, error) {
			out := struct {
				Error   string `json:"error,omitempty"`
				Receipt string `json:"receipt,omitempty"`
			}{}
			plan := store.StagePlan{Complexity: in.Complexity, Split: in.Split, SkillID: in.SkillID}
			for _, st := range in.Stages {
				gate := store.StageGate{Name: st.Name, Gate: st.Gate}
				for _, sub := range st.Subtasks {
					gate.Subtasks = append(gate.Subtasks, planNodeOf(sub))
				}
				plan.Stages = append(plan.Stages, gate)
			}
			if err := store.ValidatePlan(&plan); err != nil {
				out.Error = err.Error() + "——请修正后重新提交（最多再出一次，仍不合规将降级为不拆分）"
				return out, nil
			}
			if err := checkPlanAssignees(deps.Store, &plan); err != nil {
				out.Error = err.Error() + "——请修正后重新提交"
				return out, nil
			}
			store.NormalizePlan(&plan)
			if err := deps.Store.SetTaskPlan(deps.TaskID, &plan); err != nil {
				out.Error = err.Error()
				return out, nil
			}
			// 路线图待确认：父任务 waiting+decision（124 号 §4.2）
			if task, err := deps.Store.GetTask(deps.TaskID); err == nil {
				_, _, _ = deps.Store.ApplyTaskEvent(task.ID, store.TaskEvent{
					Kind: store.EvSuspended, Wait: store.WaitDecision,
				}, store.ActorSystem, "")
			}
			out.Receipt = "路线图已提交（" + fmt.Sprintf("%d 个阶段", len(plan.Stages)) + "）——等待用户在预览卡确认，本轮到此结束，不要继续调用工具。"
			return out, nil
		}); err == nil {
		tools = append(tools, tp)
	}
	// 2) subtask_create（把节点写入第一个尚无子任务的阶段——已有子任务的阶段不可改；落实与启动由调度器按就绪集进行）
	if ts, err := utils.InferTool("subtask_create",
		"把子任务写入计划中下一个尚无子任务的阶段（只在被唤醒落实该阶段时调用）。阶段号须为第一个尚无子任务的阶段；子任务 goal 与 acceptance 必填，可用 id／depends_on 声明依赖、用 assignee_id 指派负责人。写入后调度器会立即落实并启动其中就绪的子任务——成功后本轮收束。",
		func(ctx context.Context, in struct {
			StageNo  int             `json:"stage_no" jsonschema:"要写入的阶段号（1 起；须为第一个尚无子任务的阶段）"`
			Subtasks []planSubtaskIn `json:"subtasks"`
		}) (struct {
			Error   string `json:"error,omitempty"`
			Receipt string `json:"receipt,omitempty"`
			Count   int    `json:"count,omitempty"`
		}, error) {
			out := struct {
				Error   string `json:"error,omitempty"`
				Receipt string `json:"receipt,omitempty"`
				Count   int    `json:"count,omitempty"`
			}{}
			task, plan, err := loadParentWithPlan(deps.Store, deps.TaskID)
			if err != nil {
				out.Error = err.Error()
				return out, nil
			}
			if plan == nil || !plan.Split {
				out.Error = "该任务没有已确认的拆分计划"
				return out, nil
			}
			if in.StageNo < 1 || in.StageNo > len(plan.Stages) {
				out.Error = fmt.Sprintf("stage_no %d 越界（1~%d）", in.StageNo, len(plan.Stages))
				return out, nil
			}
			// 只写当前前沿阶段（第一个尚无子任务的阶段）
			frontier := 0
			for i := range plan.Stages {
				if len(plan.Stages[i].Subtasks) == 0 {
					frontier = i + 1
					break
				}
			}
			if frontier == 0 {
				out.Error = "全部阶段都已有子任务——已有子任务的阶段不可改"
				return out, nil
			}
			if in.StageNo != frontier {
				out.Error = fmt.Sprintf("只能写入第一个尚无子任务的阶段（当前=%d，请求=%d）；已有子任务的阶段不可改", frontier, in.StageNo)
				return out, nil
			}
			if len(in.Subtasks) == 0 {
				out.Error = "至少要写入一个子任务；这个阶段确实不需要子任务的话，用消息说明并收束"
				return out, nil
			}
			// 写入计划的副本上校验（依赖要连同既有节点一起看），通过才落库
			next := *plan
			next.Stages = append([]store.StageGate{}, plan.Stages...)
			nodes := make([]store.StageSubtask, 0, len(in.Subtasks))
			for _, sub := range in.Subtasks {
				nodes = append(nodes, planNodeOf(sub))
			}
			next.Stages[in.StageNo-1].Subtasks = nodes
			if err := store.ValidatePlan(&next); err != nil {
				out.Error = err.Error() + "——请修正后重新提交"
				return out, nil
			}
			if err := checkPlanAssignees(deps.Store, &next); err != nil {
				out.Error = err.Error() + "——请修正后重新提交"
				return out, nil
			}
			store.NormalizePlan(&next)
			// 乐观锁写入：本工具不持调度锁——调度器若刚落实了节点（回写任务 id），旧副本不覆盖它
			ok, err := deps.Store.SetTaskPlanIfUnchanged(task.ID, task.Plan, &next)
			if err != nil {
				out.Error = err.Error()
				return out, nil
			}
			if !ok {
				out.Error = "计划刚被调度器更新（有子任务落实或状态变化）——先 subtask_list 核对最新计划，再重新写入"
				return out, nil
			}
			// 落实与启动统一走调度器（api 接线的推进回调；nil=只写计划，测试面）
			if deps.OnPlanNodesAdded != nil {
				deps.OnPlanNodesAdded(task.ID)
			}
			out.Count = len(nodes)
			out.Receipt = fmt.Sprintf("已把阶段 %d 的 %d 个子任务写入计划（门=%s）——其中就绪的会立即落实并启动，本轮收束。", in.StageNo, len(nodes), next.Stages[in.StageNo-1].Gate)
			return out, nil
		}); err == nil {
		tools = append(tools, ts)
	}
	// 3) subtask_list
	if tl, err := utils.InferTool("subtask_list",
		"列出本任务的全部子任务节点（含未落实的）：节点 id、阶段号、状态、依赖——核对计划落实进度，并作为声明依赖时的 id 来源。",
		func(ctx context.Context, in struct{}) (struct {
			Subtasks []map[string]any `json:"subtasks"`
		}, error) {
			out := struct {
				Subtasks []map[string]any `json:"subtasks"`
			}{}
			task, err := deps.Store.GetTask(deps.TaskID)
			if err != nil {
				out.Subtasks = []map[string]any{{"error": err.Error()}}
				return out, nil
			}
			children, err := deps.Store.ListTasks(store.TaskFilter{ParentID: task.ID, TopLevel: false})
			if err != nil {
				out.Subtasks = []map[string]any{{"error": err.Error()}}
				return out, nil
			}
			plan, _ := store.ParseStagePlan(task.Plan)
			if plan == nil || !plan.Split {
				for _, c := range children { // 没有拆分计划的手工子任务：只列任务行
					out.Subtasks = append(out.Subtasks, map[string]any{
						"id": c.ID, "title": c.Title, "stage_no": c.StageNo, "status": c.Status, "waiting_kind": c.WaitingKind,
					})
				}
				return out, nil
			}
			for _, v := range store.BuildPlanNodeViews(plan, children) {
				row := map[string]any{"node_id": v.ID, "title": v.Title, "stage_no": v.StageNo, "state": v.State}
				if v.Task != nil {
					row["id"], row["status"], row["waiting_kind"] = v.Task.ID, v.Task.Status, v.Task.WaitingKind
				}
				if len(v.DependsOn) > 0 {
					row["depends_on"] = v.DependsOn
				}
				if v.Blocked != "" {
					row["blocked"] = v.Blocked
				}
				out.Subtasks = append(out.Subtasks, row)
			}
			return out, nil
		}); err == nil {
		tools = append(tools, tl)
	}
	// 4) deliverable_read（已确认子任务的交付摘要与产物路径——指针而非全文）
	if td, err := utils.InferTool("deliverable_read",
		"读取已完成子任务的交付卡（摘要＋产物路径）。全文用文件工具从共享工作目录读取——本工具只给指针。",
		func(ctx context.Context, in struct {
			SubtaskID string `json:"subtask_id" jsonschema:"子任务 id（subtask_list 取得）"`
		}) (struct {
			Error     string           `json:"error,omitempty"`
			Summary   string           `json:"summary,omitempty"`
			Artifacts []map[string]any `json:"artifacts,omitempty"`
		}, error) {
			out := struct {
				Error     string           `json:"error,omitempty"`
				Summary   string           `json:"summary,omitempty"`
				Artifacts []map[string]any `json:"artifacts,omitempty"`
			}{}
			sub, err := deps.Store.GetTask(in.SubtaskID)
			if err != nil {
				out.Error = err.Error()
				return out, nil
			}
			if len(sub.Deliverable) == 0 {
				out.Error = "该子任务没有交付卡（未完成或模型未申报）"
				return out, nil
			}
			var d struct {
				Summary   string `json:"summary"`
				Artifacts []struct {
					Name string `json:"name"`
					Path string `json:"path"`
				} `json:"artifacts"`
			}
			if err := json.Unmarshal(sub.Deliverable, &d); err != nil {
				out.Error = err.Error()
				return out, nil
			}
			out.Summary = d.Summary
			for _, a := range d.Artifacts {
				out.Artifacts = append(out.Artifacts, map[string]any{"name": a.Name, "path": a.Path})
			}
			return out, nil
		}); err == nil {
		tools = append(tools, td)
	}
	return tools
}

// loadParentWithPlan 任务＋计划（plan 列解析）。
func loadParentWithPlan(st *store.Store, taskID string) (*store.Task, *store.StagePlan, error) {
	task, err := st.GetTask(taskID)
	if err != nil {
		return nil, nil, err
	}
	plan, err := store.ParseStagePlan(task.Plan)
	if err != nil {
		return nil, nil, err
	}
	return task, plan, nil
}

// planRosterCap 可指派清单条数上限（场景方案 §5.3：按名称排序，超出截断并注明）。
const planRosterCap = 40

// rosterMember 可指派成员一行。
type rosterMember struct {
	kind string // agent | project
	id   string
	name string
	text string
}

// planRosterSection 编排简报的「可指派成员」段（REQ-656-0daf/M464-0daf，场景方案 §5.3）：全部非内置
// 智能体加全部项目（团队），按名称排序；工程设了默认团队时（REQ-661-4ae7）该团队和它的成员排在最前。
// 装配期组装后传给简报，运行期不查库；聊天包不新增依赖。
func (a *Assembler) planRosterSection(engineeringID string) string {
	if a == nil || a.Store == nil {
		return ""
	}
	agents, _ := a.Store.ListAgents()
	projects, _ := a.Store.ListProjects()
	nameOf := map[string]string{}
	members := []rosterMember{}
	for _, ag := range agents {
		nameOf[ag.ID] = ag.Name
		if ag.IsBuiltin {
			continue // 内置智能体（平台助手等）不进可指派清单
		}
		members = append(members, rosterMember{kind: "agent", id: ag.ID, name: ag.Name, text: rosterLine(ag.Name, ag.Description, ag.ID)})
	}
	pinnedAgent := map[string]bool{}
	defaultProject := ""
	if engineeringID != "" {
		if eng, err := a.Store.GetEngineering(engineeringID); err == nil && eng != nil {
			defaultProject = eng.DefaultProjectID
		}
	}
	for _, p := range projects {
		names := make([]string, 0, len(p.AgentIDs))
		for _, id := range p.AgentIDs {
			if n := nameOf[id]; n != "" {
				names = append(names, n)
			}
		}
		line := fmt.Sprintf("团队《%s》（id=%s）：%s；成员：%s；协调者：%s", p.Name, p.ID, p.Description,
			orDash(strings.Join(names, "、")), orDash(nameOf[p.Coordinator]))
		members = append(members, rosterMember{kind: "project", id: p.ID, name: p.Name, text: line})
		if p.ID == defaultProject {
			for _, id := range p.AgentIDs {
				pinnedAgent[id] = true
			}
		}
	}
	sort.SliceStable(members, func(i, j int) bool { return members[i].name < members[j].name })
	if defaultProject != "" {
		// 默认团队置顶、它的成员紧随其后（其余照名称序——真机冒烟实证：团队与成员同按名称排会把
		// 成员排到团队前面）
		team := []rosterMember{}
		teamAgents := []rosterMember{}
		rest := []rosterMember{}
		for _, m := range members {
			switch {
			case m.id == defaultProject:
				team = append(team, m)
			case m.kind == "agent" && pinnedAgent[m.id]:
				teamAgents = append(teamAgents, m)
			default:
				rest = append(rest, m)
			}
		}
		members = append(team, teamAgents...)
		members = append(members, rest...)
	}
	if len(members) == 0 {
		return "\n\n# 可指派成员\n当前没有可指派的成员——子任务不指派负责人时继承本任务的负责人。\n"
	}
	var b strings.Builder
	b.WriteString("\n\n# 可指派成员\n按描述把子任务派给最合适的成员：一个成员可以接多个子任务；需要多人协作的子任务派给团队（assignee_type=project）。\n")
	for i, m := range members {
		if i >= planRosterCap {
			fmt.Fprintf(&b, "（其余 %d 个成员未列出——用得上的按名称指派即可）\n", len(members)-planRosterCap)
			break
		}
		b.WriteString("- " + m.text + "\n")
	}
	return b.String()
}

func rosterLine(name, description, id string) string {
	if strings.TrimSpace(description) == "" {
		return fmt.Sprintf("%s（id=%s）", name, id)
	}
	return fmt.Sprintf("%s（id=%s）：%s", name, id, description)
}

func orDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "—"
	}
	return s
}

// planNodesOf 父任务的计划节点视图（编排简报用；没有拆分计划返回 nil）。
func (a *Assembler) planNodesOf(task *store.Task) []store.PlanNodeView {
	if a == nil || a.Store == nil || task == nil {
		return nil
	}
	plan, err := store.ParseStagePlan(task.Plan)
	if err != nil || plan == nil || !plan.Split {
		return nil
	}
	children, err := a.Store.ListTasks(store.TaskFilter{ParentID: task.ID, TopLevel: false})
	if err != nil {
		return nil
	}
	return store.BuildPlanNodeViews(plan, children)
}

// orchestratorProtocolBriefing 首跑简报（无计划时）：判定复杂度→出路线图→收束（124 号 §4.8 编排器四件事的 1~2）。
// T8：任务级手动指定的工作流技能（task.skill_id）在此点名——先读正文再出计划，并把 skill_id 写进计划。
// REQ-654/656：出计划的写法——节点 id、依赖、按可指派成员分派负责人、后续阶段可预填。
func orchestratorProtocolBriefing(task *store.Task, roster string) string {
	manual := ""
	if task != nil && task.SkillID != "" {
		manual = fmt.Sprintf("本任务已指定工作流技能（skill_id=%s）——先用 load_skill 读其正文，参照其阶段与门出路线图，并把该 skill_id 写进 plan_propose。\n", task.SkillID)
	}
	return `

# 编排协议（分层任务）
你是本任务的编排者（只编排不干活）。本轮你要：
1. 判定任务复杂度——一步能做完的用 plan_propose 提交 split=false；
2. 较复杂任务先找工作流技能：` + manual + `可用技能里挑描述与本类任务匹配的（正文写「怎么出计划」——适用判断/阶段/复杂度），用 load_skill 读正文后参照其阶段与门出路线图，并把该技能 id 写进 plan_propose 的 skill_id；没有匹配的就按通用结构自己出；
3. 用 plan_propose 提交全程路线图（阶段名＋门＋子任务）：
   - 至少给出第一阶段的子任务；后面的阶段现在就能定的可以一并预填，定不下来的留空，轮到时再拆；
   - 每个子任务给一个计划内唯一的简短 id；有先后依赖的用 depends_on 引用同阶段或更早阶段的子任务 id（只能向前依赖、不成环）；没有依赖的子任务按阶段顺序推进；
   - 按成员描述用 assignee_id 指派负责人（团队加 assignee_type=project），留空表示继承本任务的负责人；
4. 提交成功后本轮收束——路线图会进预览卡等用户确认，不要继续调用工具。
只编排不干活：具体执行由落实的子任务各自的运行承担。` + roster
}

// orchestratorBriefing 唤醒轮简报（有计划时）：按节点的计划进度＋落实指令（124 号 §4.8 编排器四件事的 3~4）。
// REQ-654-e9bf：进度从读阶段指针改为按节点状态列出，并带上节点 id 供声明依赖时引用。
func orchestratorBriefing(task *store.Task, plan *store.StagePlan, nodes []store.PlanNodeView, roster string) string {
	byStage := map[int][]store.PlanNodeView{}
	for _, n := range nodes {
		byStage[n.StageNo] = append(byStage[n.StageNo], n)
	}
	var b strings.Builder
	b.WriteString("\n\n# 编排进度（分层任务）\n你是本任务的编排者（只编排不干活）。计划进度：\n")
	if task.SkillID != "" {
		b.WriteString(fmt.Sprintf("\n本任务已指定工作流技能（skill_id=%s）——修订路线图前用 load_skill 读其正文，参照其阶段与门。\n", task.SkillID))
	}
	for i, st := range plan.Stages {
		n := i + 1
		rows := byStage[n]
		if len(st.Subtasks) == 0 {
			b.WriteString(fmt.Sprintf("%d. %s（门=%s）：还没有子任务\n", n, st.Name, st.Gate))
			continue
		}
		b.WriteString(fmt.Sprintf("%d. %s（门=%s）：\n", n, st.Name, st.Gate))
		for _, v := range rows {
			state := planNodeStateLabel(v)
			extra := ""
			if len(v.DependsOn) > 0 {
				extra = "，依赖 " + strings.Join(v.DependsOn, "、")
			}
			if v.Blocked != "" {
				extra += "（" + v.Blocked + "）"
			}
			fmt.Fprintf(&b, "   - %s [%s] %s%s\n", v.ID, state, v.Title, extra)
		}
	}
	b.WriteString("刚被唤醒说明前面的阶段已全部了结：用 subtask_list 核对进度、deliverable_read 读取已完成子任务的交付，然后把子任务写入下一个还没有子任务的阶段（subtask_create，可声明依赖、指派负责人）；若判断不再需要拆出子任务，用消息说明并收束。已有子任务的阶段不可改；修订路线图请说明理由（会进时间线）。\n")
	b.WriteString(roster)
	return b.String()
}

// planNodeStateLabel 节点状态的编排简报标签。
func planNodeStateLabel(v store.PlanNodeView) string {
	switch v.State {
	case store.NodePending:
		if v.Ready {
			return "就绪待启动"
		}
		return "未启动"
	case store.NodeBlocked:
		return "受阻"
	case store.NodeSkipped:
		return "已跳过"
	}
	return v.State
}
