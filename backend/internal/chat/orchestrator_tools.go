package chat

// REQ-642-c3b2/M450-c3b2 编排器五工具（124 号 §4.8）：plan_propose／subtask_create／subtask_list／
// deliverable_read＋ask_human（复用）。只认「计划」这一个结构，不含场景知识；协议纪律单点：
// 只编排不干活、只落实当前阶段、提交后停止。挂载面=顶层任务（parent_id 空）的绑定会话——
// 分层编排的父任务运行；子任务会话与普通会话不挂载。

import (
	"context"
	"encoding/json"
	"fmt"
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
	// OnSubtasksCreated REQ-642 T7：落实阶段子任务后的启动回调（api 接线：建绑定会话＋detached
	// 启动——第一阶段走 plan/confirm 端点同语义；nil=只落任务不启动，测试面用）。
	OnSubtasksCreated func(created []*store.Task)
}

// orchestratorTools 编排器工具族（plan 尚未确认时全量挂载；路线图确认后按需挂 subtask_create）。
func orchestratorTools(deps OrchestratorToolDeps) []einotool.BaseTool {
	tools := []einotool.BaseTool{}
	// 1) plan_propose
	if tp, err := utils.InferTool("plan_propose",
		"提交分层路线图（结构化计划）。机制校验：阶段≤8、单阶段子任务≤8、每个子任务 goal 与 acceptance 非空、gate∈{confirm,auto}。不合规会被退回——重新出一次；仍不合规将降级为不拆分。提交成功后本轮应直接收束（等待用户确认路线图）。",
		func(ctx context.Context, in struct {
			Complexity string `json:"complexity" jsonschema:"复杂度：high|medium|low"`
			SkillID    string `json:"skill_id,omitempty" jsonschema:"参照的工作流技能 id（按技能描述匹配或任务指定；无=留空）"`
			Split      bool   `json:"split" jsonschema:"是否拆分（低复杂度=false，单层执行）"`
			Stages     []struct {
				Name     string `json:"name"`
				Gate     string `json:"gate"`
				Subtasks []struct {
					Title      string   `json:"title"`
					Kind       string   `json:"kind,omitempty"`
					AssigneeID string   `json:"assignee_id,omitempty"`
					Goal       string   `json:"goal"`
					Acceptance []string `json:"acceptance"`
				} `json:"subtasks,omitempty"`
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
					gate.Subtasks = append(gate.Subtasks, store.StageSubtask{
						Title: sub.Title, Kind: sub.Kind, AssigneeID: sub.AssigneeID,
						Goal: sub.Goal, Acceptance: sub.Acceptance,
					})
				}
				plan.Stages = append(plan.Stages, gate)
			}
			if err := store.ValidatePlan(&plan); err != nil {
				out.Error = err.Error() + "——请修正后重新提交（最多再出一次，仍不合规将降级为不拆分）"
				return out, nil
			}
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
	// 2) subtask_create（只落实当前前沿阶段的子任务——已落实阶段不可改）
	if ts, err := utils.InferTool("subtask_create",
		"落实计划中下一个未落实阶段的子任务（只在被唤醒落实下一阶段时调用）。阶段号须为第一个尚无子任务的阶段；子任务 goal 与 acceptance 必填。落实成功后本轮收束（阶段门会按子任务完成情况推进）。",
		func(ctx context.Context, in struct {
			StageNo  int `json:"stage_no" jsonschema:"要落实的阶段号（1 起；须为第一个尚无子任务的阶段）"`
			Subtasks []struct {
				Title      string   `json:"title"`
				Kind       string   `json:"kind,omitempty"`
				AssigneeID string   `json:"assignee_id,omitempty"`
				Goal       string   `json:"goal"`
				Acceptance []string `json:"acceptance"`
			} `json:"subtasks"`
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
			// 只落实当前前沿阶段（第一个尚无子任务的阶段）
			frontier := 0
			for i := range plan.Stages {
				subs, _ := deps.Store.StageSubtasks(task.ID, i+1)
				if len(subs) == 0 {
					frontier = i + 1
					break
				}
			}
			if frontier == 0 || in.StageNo != frontier {
				out.Error = fmt.Sprintf("只能落实第一个尚无子任务的阶段（当前=%d，请求=%d）；已落实阶段不可改", frontier, in.StageNo)
				return out, nil
			}
			gate := plan.Stages[in.StageNo-1].Gate
			subs := make([]store.StageSubtask, 0, len(in.Subtasks))
			for _, sub := range in.Subtasks {
				subs = append(subs, store.StageSubtask{
					Title: sub.Title, Kind: sub.Kind, AssigneeID: sub.AssigneeID,
					Goal: sub.Goal, Acceptance: sub.Acceptance,
				})
			}
			created, err := deps.Store.FulfilPlanStage(task, in.StageNo, subs, gate)
			if err != nil {
				out.Error = err.Error()
				return out, nil
			}
			// 落实即启动（124 号 §4.8「确认后落实并启动」在后续阶段同理）：api 接线的启动回调
			if deps.OnSubtasksCreated != nil {
				deps.OnSubtasksCreated(created)
			}
			out.Count = len(created)
			out.Receipt = fmt.Sprintf("已落实阶段 %d 的 %d 个子任务（门=%s）——本轮收束，阶段完成后再唤醒。", in.StageNo, len(created), gate)
			return out, nil
		}); err == nil {
		tools = append(tools, ts)
	}
	// 3) subtask_list
	if tl, err := utils.InferTool("subtask_list",
		"列出本任务的全部子任务（含阶段号、状态、等待子类）——核对计划落实进度。",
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
			for _, c := range children {
				out.Subtasks = append(out.Subtasks, map[string]any{
					"id": c.ID, "title": c.Title, "stage_no": c.StageNo,
					"status": c.Status, "waiting_kind": c.WaitingKind,
				})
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

// orchestratorProtocolBriefing 首跑简报（无计划时）：判定复杂度→出路线图→收束（124 号 §4.8 编排器四件事的 1~2）。
// T8：任务级手动指定的工作流技能（task.skill_id）在此点名——先读正文再出计划，并把 skill_id 写进计划。
func orchestratorProtocolBriefing(task *store.Task) string {
	manual := ""
	if task != nil && task.SkillID != "" {
		manual = fmt.Sprintf("本任务已指定工作流技能（skill_id=%s）——先用 load_skill 读其正文，参照其阶段与门出路线图，并把该 skill_id 写进 plan_propose。\n", task.SkillID)
	}
	return `

# 编排协议（分层任务）
你是本任务的编排者（只编排不干活）。本轮你要：
1. 判定任务复杂度——一步能做完的用 plan_propose 提交 split=false；
2. 较复杂任务先找工作流技能：` + manual + `可用技能里挑描述与本类任务匹配的（正文写「怎么出计划」——适用判断/阶段/复杂度），用 load_skill 读正文后参照其阶段与门出路线图，并把该技能 id 写进 plan_propose 的 skill_id；没有匹配的就按通用结构自己出；
3. 用 plan_propose 提交全程路线图（阶段名＋门＋第一阶段的子任务拆分）；
4. 提交成功后本轮收束——路线图会进预览卡等用户确认，不要继续调用工具。
只编排不干活：具体执行由落实的子任务各自的运行承担。`
}

// orchestratorBriefing 唤醒轮简报（有计划时）：计划进度＋当前阶段＋落实指令（124 号 §4.8 编排器四件事的 3~4）。
func orchestratorBriefing(task *store.Task, plan *store.StagePlan) string {
	var b strings.Builder
	b.WriteString("\n\n# 编排进度（分层任务）\n你是本任务的编排者（只编排不干活）。计划如下：\n")
	if task.SkillID != "" {
		b.WriteString(fmt.Sprintf("\n本任务已指定工作流技能（skill_id=%s）——修订路线图前用 load_skill 读其正文，参照其阶段与门。\n", task.SkillID))
	}
	for i, st := range plan.Stages {
		state := "未落实"
		if i+1 < task.StageNo {
			state = "已落实"
		} else if i+1 == task.StageNo {
			state = "当前阶段"
		}
		b.WriteString(fmt.Sprintf("%d. %s（门=%s，%s）\n", i+1, st.Name, st.Gate, state))
	}
	b.WriteString(fmt.Sprintf("当前阶段=%d。\n", task.StageNo))
	b.WriteString("刚被唤醒说明当前阶段已全部完成——用 subtask_list 核对进度、deliverable_read 读取已完成子任务的交付，然后落实下一阶段的子任务（subtask_create）；若当前是最后一个阶段已收束，用消息把父任务送到整体确认（不需要再调用工具）。已落实阶段不可改；修订路线图请说明理由（会进时间线）。\n")
	return b.String()
}
