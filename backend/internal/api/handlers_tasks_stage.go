package api

// REQ-642-c3b2/M450-c3b2 分层任务 API（124 号 §4.8/§5）：子任务清单（按阶段分组）、路线图确认
// （服务端按计划落实第一阶段并启动，不再经模型）、路线图打回（编排器重出）、阶段门检测与编排器
// 唤醒（阶段完成→唤醒；末阶段→父任务整体确认）。

import (
	"log"
	"net/http"

	"github.com/ontoagents/ontoagents/backend/internal/chat"
	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// stageChildrenResp 子任务按阶段分组（阶段视图数据面）。
type stageChildrenResp struct {
	StageNo int           `json:"stage_no"`
	Gate    string        `json:"gate,omitempty"`
	Name    string        `json:"name,omitempty"`
	Tasks   []*store.Task `json:"tasks"`
}

// taskChildren GET /api/tasks/{id}/children——子任务按阶段分组（父任务阶段视图数据面；T7）。
func (s *Server) taskChildren(w http.ResponseWriter, r *http.Request) {
	parent, err := s.Store.GetTask(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	children, err := s.Store.ListTasks(store.TaskFilter{ParentID: parent.ID, TopLevel: false})
	if err != nil {
		writeErr(w, err)
		return
	}
	plan, _ := store.ParseStagePlan(parent.Plan)
	byStage := map[int][]*store.Task{}
	maxStage := 0
	for _, c := range children {
		byStage[c.StageNo] = append(byStage[c.StageNo], c)
		if c.StageNo > maxStage {
			maxStage = c.StageNo
		}
	}
	groups := []stageChildrenResp{}
	for n := 1; n <= maxStage; n++ {
		g := stageChildrenResp{StageNo: n, Tasks: byStage[n]}
		if plan != nil && n <= len(plan.Stages) {
			g.Gate = plan.Stages[n-1].Gate
			g.Name = plan.Stages[n-1].Name
		}
		if g.Tasks == nil {
			g.Tasks = []*store.Task{}
		}
		groups = append(groups, g)
	}
	if groups == nil {
		groups = []stageChildrenResp{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"groups": groups, "total": len(children)})
}

// planConfirmReq 路线图确认载荷（可选修订：确认时携带修改后的计划则覆盖原计划）。
type planConfirmReq struct {
	Plan *store.StagePlan `json:"plan,omitempty"`
}

// taskPlanConfirm POST /api/tasks/{id}/plan/confirm——确认路线图（预览门过门）：服务端按计划
// 落实第一阶段子任务并启动（不再经模型）；父任务回进行中；可选携带修订后的计划。
func (s *Server) taskPlanConfirm(w http.ResponseWriter, r *http.Request) {
	task, err := s.Store.GetTask(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	var req planConfirmReq
	if err := decodeJSONAllowEmpty(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	plan, err := store.ParseStagePlan(task.Plan)
	if err != nil || plan == nil || !plan.Split {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "该任务没有待确认的拆分计划"})
		return
	}
	if req.Plan != nil { // 用户在预览卡修订过——覆盖并重新校验
		if err := store.ValidatePlan(req.Plan); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		plan = req.Plan
		if err := s.Store.SetTaskPlan(task.ID, plan); err != nil {
			writeErr(w, err)
			return
		}
	}
	if task.Status != store.TaskTodo && !(task.Status == store.TaskWaiting && task.WaitingKind == store.WaitDecision) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "任务当前状态不接受路线图确认（" + task.Status + "）"})
		return
	}
	// 落实第一阶段（不再经模型）＋父任务回进行中
	created, err := s.Store.FulfilPlanStage(task, 1, plan.Stages[0].Subtasks, plan.Stages[0].Gate)
	if err != nil {
		writeErr(w, err)
		return
	}
	if _, applied, err := s.Store.CommitTaskTransition(task, store.TaskInProgress, "", "plan_confirmed", store.ActorUser, ""); err != nil {
		writeErr(w, err)
		return
	} else if !applied {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "任务状态已被并发操作改变，请刷新后重试"})
		return
	}
	// 启动第一阶段子任务（detached——落实后立刻跑，不再经模型）
	for _, sub := range created {
		if conv, err := s.ensureTaskConversation(sub); err == nil {
			s.launchTaskRunDetached(conv.ID, taskStartInstruction)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"started": len(created), "stage_no": 1})
}

// taskPlanReject POST /api/tasks/{id}/plan/reject——打回路线图（编排器重出；已落实阶段不可改）。
func (s *Server) taskPlanReject(w http.ResponseWriter, r *http.Request) {
	task, err := s.Store.GetTask(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	var req struct {
		Content string `json:"content"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if task.Plan == nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "该任务没有已提交的计划"})
		return
	}
	// 父任务回进行中（编排器重出），打回理由进时间线
	if _, applied, err := s.Store.CommitTaskTransition(task, store.TaskInProgress, "", "plan_rejected", store.ActorUser, ""); err != nil {
		writeErr(w, err)
		return
	} else if applied && req.Content != "" {
		_, _ = s.Store.CreateTaskComment(task.ID, req.Content, "")
	}
	// 唤醒编排器重出（detached；编排器简报带计划——重新 plan_propose 覆盖）
	if task.ConversationID != "" {
		instruction := "路线图被用户打回"
		if req.Content != "" {
			instruction += "：" + req.Content
		}
		instruction += "。请根据理由修订后重新用 plan_propose 提交路线图。"
		s.launchTaskRunDetached(task.ConversationID, instruction)
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "1"})
}

// stageGateCheck 阶段门检测（子任务转 done 后调用，REQ-642 T7）：当前阶段全部 done→
// 非末阶段唤醒编排器落实下一阶段；末阶段→父任务 waiting+deliverable 整体确认。
// 同时上卷父任务状态（124 号 §4.2 末）。
func (s *Server) stageGateCheck(sub *store.Task) {
	if sub.ParentID == "" {
		return
	}
	parent, err := s.Store.GetTask(sub.ParentID)
	if err != nil || parent.Status == store.TaskDone || parent.Status == store.TaskCancelled {
		return
	}
	plan, err := store.ParseStagePlan(parent.Plan)
	if err != nil || plan == nil || !plan.Split {
		// 非计划驱动的子任务：只上卷父任务状态
		if _, changed, err := s.Store.RollupParentStatus(parent.ID); err == nil && changed {
			log.Printf("[task] 父任务 %s 状态上卷（非计划子任务）", parent.ID)
		}
		return
	}
	done, err := s.Store.PlanStageDone(parent.ID, sub.StageNo)
	if err != nil || !done {
		// 阶段未完成：上卷父任务状态（子任务等你/进行中→父卷动）
		if _, changed, err := s.Store.RollupParentStatus(parent.ID); err == nil && changed {
			log.Printf("[task] 父任务 %s 状态上卷", parent.ID)
		}
		return
	}
	// 阶段完成
	last := sub.StageNo >= len(plan.Stages)
	if last {
		// 末阶段完成→父任务 waiting+deliverable 做整体确认（父任务只能经整体确认进已完成）
		if _, applied, err := s.Store.CommitTaskTransition(parent, store.TaskWaiting, store.WaitDeliverable,
			"全部阶段完成——整体确认", store.ActorSystem, ""); err == nil && applied {
			log.Printf("[task] %s 全部阶段完成——整体确认", parent.ID)
		}
		return
	}
	// 非末阶段完成→唤醒编排器落实下一阶段（去重：父会话已有运行则不重复；wake_count 上限沿用 §4.6）
	if parent.WakeCount >= TaskWakeLimit {
		_, _, _ = s.Store.ApplyTaskEvent(parent.ID, store.TaskEvent{Kind: store.EvWakeLimit}, store.ActorSystem, "")
		return
	}
	if s.Chat.Running(parent.ConversationID) {
		return
	}
	if _, err := s.Store.IncrementTaskWakeCount(parent.ID); err != nil {
		return
	}
	log.Printf("[task] %s 阶段 %d 完成——唤醒编排器落实下一阶段", parent.ID, sub.StageNo)
	s.launchTaskRunDetached(parent.ConversationID, taskStageWakeInstruction)
}

// wireTaskStageHooks 观察器接线（REQ-642 T7）：子任务状态变化→父任务上卷＋阶段门检测。
// 确认端点（用户确认子任务）在本文件 confirmTask 处直调 stageGateCheck。
func (s *Server) wireTaskStageHooks(obs *chat.TaskRunObserver) {
	obs.OnChildTransition = func(taskID, _, to string) {
		t, err := s.Store.GetTask(taskID)
		if err != nil || t.ParentID == "" {
			return
		}
		if to == store.TaskDone {
			s.stageGateCheck(t)
		} else {
			if _, changed, err := s.Store.RollupParentStatus(t.ParentID); err == nil && changed {
				log.Printf("[task] 父任务 %s 状态上卷（%s）", t.ParentID, to)
			}
		}
	}
}
