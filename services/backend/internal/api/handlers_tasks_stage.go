package api

// REQ-642-c3b2/M450-c3b2 分层任务 API（124 号 §4.8/§5）：子任务清单（按阶段分组）、路线图确认、
// 路线图打回（编排器重出）、沉淀为工作流技能草稿（REQ-643 T8）。
//
// REQ-654-e9bf/M462-e9bf 任务依赖调度（场景方案 §5.1）：推进收敛为单入口 advancePlan——按就绪集落实并
// 启动子任务、做三条互斥的收束判定（整体确认／唤醒编排器／等你处理受阻）、其余情况上卷父任务状态。
// 调用点：子任务运行终态的回调、用户确认/取消/删除子任务、路线图确认、编排器 subtask_create 写入
// 节点、受阻节点的人工处置。父任务级互斥——多个子任务同时到终态会并发触发，串行化保证不重复落实。
//
// 就绪规则（存储层 BuildPlanNodeViews 单点）：写了依赖的节点等声明的依赖全部完成（可跨阶段提前开始）；
// 没写依赖的节点第一阶段确认即就绪、其余阶段等上一阶段全部了结——没有依赖的计划行为与过去一致。
// 调度器只自动启动从未启动过的节点：被用户停止或运行失败的子任务仍由用户手动启动；进程重启后对账
// 回退为待开始的子任务不自动续排（自动续排会与「暂停」冲突）。

import (
	"fmt"
	"log"
	"net/http"
	"strings"

	"github.com/ontoagents/ontoagents/backend/internal/chat"
	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// planConcurrencyCap 同时运行的子任务上限（场景方案 §5.1 护栏，沿 workflow 包并行上限 4 的口径；
// 达到上限的就绪节点留到下一轮触发）。
const planConcurrencyCap = 4

// stageChildrenResp 子任务按阶段分组（阶段视图数据面）：tasks=已落实的任务行；nodes=全部计划节点
// 的状态视图（含未落实、受阻、已跳过——REQ-654-e9bf）。
type stageChildrenResp struct {
	StageNo int                  `json:"stage_no"`
	Gate    string               `json:"gate,omitempty"`
	Name    string               `json:"name,omitempty"`
	Tasks   []*store.Task        `json:"tasks"`
	Nodes   []store.PlanNodeView `json:"nodes"`
}

// taskChildren GET /api/tasks/{id}/children——子任务按阶段分组（父任务阶段视图数据面；T7）。
// REQ-654-e9bf：每个阶段同时返回全部计划节点，顶层 nodes 为扁平清单。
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
	split := plan != nil && plan.Split
	var nodes []store.PlanNodeView
	if split {
		nodes = store.BuildPlanNodeViews(plan, children)
	}
	byStage := map[int][]*store.Task{}
	nodesByStage := map[int][]store.PlanNodeView{}
	maxStage := 0
	for _, c := range children {
		byStage[c.StageNo] = append(byStage[c.StageNo], c)
		if c.StageNo > maxStage {
			maxStage = c.StageNo
		}
	}
	for _, n := range nodes {
		nodesByStage[n.StageNo] = append(nodesByStage[n.StageNo], n)
	}
	if split && len(plan.Stages) > maxStage {
		maxStage = len(plan.Stages)
	}
	groups := []stageChildrenResp{}
	for n := 1; n <= maxStage; n++ {
		g := stageChildrenResp{StageNo: n, Tasks: byStage[n], Nodes: nodesByStage[n]}
		if split && n <= len(plan.Stages) {
			g.Gate = plan.Stages[n-1].Gate
			g.Name = plan.Stages[n-1].Name
		}
		if g.Tasks == nil {
			g.Tasks = []*store.Task{}
		}
		if g.Nodes == nil {
			g.Nodes = []store.PlanNodeView{}
		}
		groups = append(groups, g)
	}
	if nodes == nil {
		nodes = []store.PlanNodeView{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"groups": groups, "total": len(children), "nodes": nodes})
}

// planConfirmReq 路线图确认载荷（可选修订：确认时携带修改后的计划则覆盖原计划）。
type planConfirmReq struct {
	Plan *store.StagePlan `json:"plan,omitempty"`
}

// taskPlanConfirm POST /api/tasks/{id}/plan/confirm——确认路线图（预览门过门）：父任务回进行中，
// 调度器落实首批就绪的节点并启动（不再经模型；没有依赖的计划首批即第一阶段）；可选携带修订后的
// 计划（校验机制规则与负责人存在性）。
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
	if req.Plan != nil { // 用户在预览卡修订过——覆盖并重新校验
		if err := s.validatePlanForConfirm(req.Plan); err != nil {
			writeErr(w, err)
			return
		}
	}
	s.planMu.Lock()
	defer s.planMu.Unlock()
	// 锁内重读：确认与调度器推进（子任务回执触发的落实）不交错
	task, err = s.Store.GetTask(task.ID)
	if err != nil {
		writeErr(w, err)
		return
	}
	plan, err := store.ParseStagePlan(task.Plan)
	if err != nil || plan == nil || !plan.Split {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "该任务没有待确认的拆分计划"})
		return
	}
	if req.Plan != nil {
		plan = req.Plan
	} else {
		store.NormalizePlan(plan) // 存量计划补节点标识（没有依赖的计划行为不变）
	}
	if task.Status != store.TaskTodo && !(task.Status == store.TaskWaiting && task.WaitingKind == store.WaitDecision) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "任务当前状态不接受路线图确认（" + task.Status + "）"})
		return
	}
	if err := s.Store.SetTaskPlan(task.ID, plan); err != nil {
		writeErr(w, err)
		return
	}
	// 父任务回进行中（先于落实——状态不符时不留已落实的子任务）
	if _, applied, err := s.Store.CommitTaskTransition(task, store.TaskInProgress, "", "plan_confirmed", store.ActorUser, ""); err != nil {
		writeErr(w, err)
		return
	} else if !applied {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "任务状态已被并发操作改变，请刷新后重试"})
		return
	}
	res := s.advancePlanLocked(task.ID, "plan_confirmed")
	stageNo := res.StageNo
	if stageNo == 0 {
		stageNo = 1
	}
	writeJSON(w, http.StatusOK, map[string]any{"started": res.Launched, "stage_no": stageNo})
}

// validatePlanForConfirm 确认端点收到修订计划时的校验：机制规则＋带负责人的节点须指向存在的智能体或团队。
func (s *Server) validatePlanForConfirm(plan *store.StagePlan) error {
	if plan == nil || !plan.Split {
		return &store.HTTPError{Status: http.StatusBadRequest, Msg: "路线图须为拆分计划（split=true）"}
	}
	if err := store.ValidatePlan(plan); err != nil {
		return &store.HTTPError{Status: http.StatusBadRequest, Msg: err.Error()}
	}
	store.NormalizePlan(plan)
	for i, st := range plan.Stages {
		for j, sub := range st.Subtasks {
			if strings.TrimSpace(sub.AssigneeID) == "" {
				continue
			}
			typ := sub.AssigneeType
			if typ == "" {
				typ = store.AssigneeAgent
			}
			if err := s.Store.CheckTaskAssignee(typ, sub.AssigneeID); err != nil {
				return &store.HTTPError{Status: http.StatusBadRequest,
					Msg: fmt.Sprintf("阶段 %d 子任务 %d 的负责人不存在（%s：%s）", i+1, j+1, typ, sub.AssigneeID)}
			}
		}
	}
	return nil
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

// planAdvance 一次调度推进的结果（路线图确认端点的回执）。
type planAdvance struct {
	Launched int // 本次启动的子任务数
	StageNo  int // 本次落实的最低阶段号（0=本次没有落实）
}

// advancePlan 调度器单入口（持父任务级调度锁）。why 只进日志。
func (s *Server) advancePlan(parentID, why string) planAdvance {
	s.planMu.Lock()
	defer s.planMu.Unlock()
	return s.advancePlanLocked(parentID, why)
}

// advancePlanLocked 调度器本体（调用方须持 planMu）。
func (s *Server) advancePlanLocked(parentID, why string) planAdvance {
	parent, err := s.Store.GetTask(parentID)
	if err != nil || parent.Status == store.TaskDone || parent.Status == store.TaskCancelled {
		return planAdvance{}
	}
	plan, err := store.ParseStagePlan(parent.Plan)
	if err != nil || plan == nil || !plan.Split {
		// 非计划驱动的子任务：只上卷父任务状态
		s.rollupParent(parent.ID, why)
		return planAdvance{}
	}
	if parent.Status == store.TaskTodo || (parent.Status == store.TaskWaiting && parent.WaitingKind == store.WaitDecision) {
		// 路线图未确认（或任务尚未开始）：不落实、不启动
		return planAdvance{}
	}
	children, err := s.Store.ListTasks(store.TaskFilter{ParentID: parent.ID, TopLevel: false})
	if err != nil {
		return planAdvance{}
	}
	nodes := store.BuildPlanNodeViews(plan, children)

	// ① 就绪集：并发上限内落实就绪的节点并启动
	res := planAdvance{}
	busy := s.planBusy(nodes)
	if free := planConcurrencyCap - busy; free > 0 {
		var refs []store.PlanNodeRef
		for i := range nodes {
			if len(refs) >= free {
				break
			}
			if v := &nodes[i]; v.State == store.NodePending && v.Ready {
				refs = append(refs, store.PlanNodeRef{Stage: v.StageNo - 1, Index: v.Index})
			}
		}
		if len(refs) > 0 {
			created, err := s.Store.FulfilPlanNodes(parent.ID, plan, refs)
			if err != nil {
				log.Printf("[task] %s 落实计划节点失败: %v", parent.ID, err)
			} else {
				res.StageNo = refs[0].Stage + 1
				for _, c := range created {
					s.launchPlanNode(c)
				}
				res.Launched = len(created)
			}
		}
	}

	// ② 收束判定（三条互斥）
	if planComplete(plan, nodes) {
		// 全部落实且全部了结 → 父任务转「等你·待确认交付」，即整体确认（父任务只能经整体确认进已完成）
		if _, applied, err := s.Store.CommitTaskTransition(parent, store.TaskWaiting, store.WaitDeliverable,
			"全部子任务已了结——整体确认", store.ActorSystem, ""); err == nil && applied {
			log.Printf("[task] %s 全部阶段完成——整体确认（全部子任务已了结）", parent.ID)
		}
		return res
	}
	if busy+res.Launched == 0 { // 没有在途子任务
		if s.wakePlanOrchestrator(parent, plan, nodes) {
			return res
		}
		if blocked := blockedNodeTitles(nodes); len(blocked) > 0 {
			// 有子任务受阻（显式依赖已取消/被跳过）且无从推进 → 交人处理。父任务可能已在「等你」
			// （如刚取消了等确认的子任务）——状态不变也要在日志留痕
			if parent.Status != store.TaskWaiting || parent.WaitingKind != store.WaitQuestion {
				if _, applied, err := s.Store.CommitTaskTransition(parent, store.TaskWaiting, store.WaitQuestion,
					"子任务受阻："+strings.Join(blocked, "、")+"——在阶段视图跳过或仍然启动", store.ActorSystem, ""); err == nil && applied {
					log.Printf("[task] %s 子任务受阻——等你处理: %s", parent.ID, strings.Join(blocked, "、"))
				}
			} else {
				log.Printf("[task] %s 子任务受阻——等你处理（父任务已在等你）: %s", parent.ID, strings.Join(blocked, "、"))
			}
			return res
		}
	}
	// 其余情况：等下一次触发；父任务状态按子任务上卷
	s.rollupParent(parent.ID, why)
	return res
}

// planBusy 占用并发额度的子任务数：进行中的，加上「启动中」的（调度器刚落实、运行尚未开始——任务行
// 还是待开始且没有任何状态记录）。被用户停止后回到待开始的子任务有状态记录，不占额度。
func (s *Server) planBusy(nodes []store.PlanNodeView) int {
	busy := 0
	for i := range nodes {
		v := &nodes[i]
		if v.Task == nil {
			continue
		}
		switch {
		case v.State == store.NodeProgress:
			busy++
		case v.State == store.NodeTodo && v.Launched:
			if has, err := s.Store.HasTaskStatusLog(v.TaskID); err == nil && !has {
				busy++
			}
		}
	}
	return busy
}

// planComplete 计划是否全部落实且全部节点了结（整体确认的判据）：每个阶段都有节点，且全部节点
// done/cancelled/skipped。
func planComplete(plan *store.StagePlan, nodes []store.PlanNodeView) bool {
	if len(nodes) == 0 {
		return false
	}
	for i := range plan.Stages {
		if len(plan.Stages[i].Subtasks) == 0 {
			return false
		}
	}
	for i := range nodes {
		if !nodes[i].NodeSettled() {
			return false
		}
	}
	return true
}

// blockedNodeTitles 受阻节点的标题。
func blockedNodeTitles(nodes []store.PlanNodeView) []string {
	var out []string
	for i := range nodes {
		if nodes[i].State == store.NodeBlocked {
			out = append(out, "「"+nodes[i].Title+"」")
		}
	}
	return out
}

// wakePlanOrchestrator 第一个没有任何节点的阶段就绪（阶段 1 空＝确认时即就绪；其余等上一阶段全部
// 了结）时唤醒编排器落实它——现行为（124 号 §4.8 滚动填实）。去重与上限沿 §4.6：父会话已有运行
// 不重复；wake_count 达上限转「等你·失败」交人处理。返回是否已处理（已唤醒或已转失败）。
func (s *Server) wakePlanOrchestrator(parent *store.Task, plan *store.StagePlan, nodes []store.PlanNodeView) bool {
	first := 0
	for i := range plan.Stages {
		if len(plan.Stages[i].Subtasks) == 0 {
			first = i + 1
			break
		}
	}
	if first == 0 {
		return false
	}
	if first > 1 && !stageSettled(nodes, first-1) {
		return false
	}
	if parent.WakeCount >= TaskWakeLimit {
		_, _, _ = s.Store.ApplyTaskEvent(parent.ID, store.TaskEvent{Kind: store.EvWakeLimit}, store.ActorSystem, "")
		return true
	}
	if parent.ConversationID == "" || s.Chat.IsRunning(parent.ConversationID) {
		return false
	}
	if _, err := s.Store.IncrementTaskWakeCount(parent.ID); err != nil {
		return false
	}
	if first > 1 {
		log.Printf("[task] %s 阶段 %d 完成——唤醒编排器落实下一阶段（阶段 %d 待填实）", parent.ID, first-1, first)
	} else {
		log.Printf("[task] %s 阶段 1 待填实——唤醒编排器", parent.ID)
	}
	s.launchTaskRunDetached(parent.ConversationID, taskStageWakeInstruction)
	return true
}

// stageSettled 某阶段的全部节点是否了结。
func stageSettled(nodes []store.PlanNodeView, stageNo int) bool {
	seen := false
	for i := range nodes {
		if nodes[i].StageNo != stageNo {
			continue
		}
		seen = true
		if !nodes[i].NodeSettled() {
			return false
		}
	}
	return seen
}

// rollupParent 父任务状态按子任务上卷（124 号 §4.2 末）。
func (s *Server) rollupParent(parentID, why string) {
	if _, changed, err := s.Store.RollupParentStatus(parentID); err == nil && changed {
		log.Printf("[task] 父任务 %s 状态上卷（%s）", parentID, why)
	}
}

// launchPlanNode 启动一个刚落实的子任务（建绑定会话＋脱离请求发起运行）。绑定会话失败不静默——
// 状态记录落 launch_failed，子任务停在待开始，可手动启动或取消（不留「进行中却起不来」的悬置态）。
func (s *Server) launchPlanNode(t *store.Task) {
	if s.planLauncher != nil { // 测试桩：记录启动意图而不真正发起运行
		s.planLauncher(t)
		return
	}
	conv, err := s.ensureTaskConversation(t)
	if err != nil {
		log.Printf("[task] 子任务 %s 绑定会话失败: %v", t.ID, err)
		_, _, _ = s.Store.CommitTaskTransition(t, store.TaskTodo, "", "launch_failed", store.ActorSystem, "")
		return
	}
	s.launchTaskRunDetached(conv.ID, taskStartInstruction)
}

// taskPlanNodeResolve POST /api/tasks/{id}/plan/nodes/{node}/resolve {action}——未落实节点的人工处置
// （REQ-654-e9bf）。skip＝跳过该子任务（计为终态，不阻塞整体确认；依赖它的下游会随之受阻）；
// launch＝仍然启动（不再等依赖，立即落实并启动——只对受阻节点开放）。已落实的子任务用取消/启动。
// 处置后立即推进一次调度。
func (s *Server) taskPlanNodeResolve(w http.ResponseWriter, r *http.Request) {
	parent, err := s.Store.GetTask(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	nodeID := r.PathValue("node")
	var req struct {
		Action string `json:"action"`
	}
	if err := decodeJSONAllowEmpty(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if req.Action != "skip" && req.Action != "launch" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "action 须为 skip 或 launch"})
		return
	}
	s.planMu.Lock()
	defer s.planMu.Unlock()
	latest, _ := s.Store.GetTask(parent.ID)
	plan, err := store.ParseStagePlan(latest.Plan)
	if err != nil || plan == nil || !plan.Split {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "该任务没有拆分计划"})
		return
	}
	children, _ := s.Store.ListTasks(store.TaskFilter{ParentID: parent.ID, TopLevel: false})
	var target *store.PlanNodeView
	for _, v := range store.BuildPlanNodeViews(plan, children) {
		if v.ID == nodeID {
			vv := v
			target = &vv
		}
	}
	if target == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "计划里没有这个子任务"})
		return
	}
	switch req.Action {
	case "skip":
		if target.State != store.NodePending && target.State != store.NodeBlocked && target.State != store.NodeSkipped {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "只有未落实的子任务可以跳过——已落实的请用「取消」"})
			return
		}
		if err := s.Store.SetPlanNodeSkipped(parent.ID, nodeID, true); err != nil {
			writeErr(w, err)
			return
		}
	case "launch":
		if target.State != store.NodeBlocked {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "只有受阻的子任务可以「仍然启动」（未落实且依赖已取消或被跳过）"})
			return
		}
		created, err := s.Store.FulfilPlanNodes(parent.ID, plan, []store.PlanNodeRef{{Stage: target.StageNo - 1, Index: target.Index}})
		if err != nil {
			writeErr(w, err)
			return
		}
		for _, c := range created {
			s.launchPlanNode(c)
		}
	}
	s.advancePlanLocked(parent.ID, "node_"+req.Action)
	writeJSON(w, http.StatusOK, map[string]string{"ok": "1"})
}

// wireTaskStageHooks 观察器接线（REQ-642 T7；REQ-654 起收敛为调度器单入口）：子任务运行终态且状态
// 发生转移 → 推进父任务的调度。确认/取消/删除端点在各自 handler 直调 advancePlan。
func (s *Server) wireTaskStageHooks(obs *chat.TaskRunObserver) {
	obs.OnChildTransition = func(taskID, _, to string) {
		t, err := s.Store.GetTask(taskID)
		if err != nil || t.ParentID == "" {
			return
		}
		s.advancePlan(t.ParentID, "child_"+to)
	}
}

// skillDraft 沉淀出的工作流技能草稿（124 号 §4.8「取实际的阶段与子任务结构生成技能草稿，
// 经技能编辑界面确认后保存」——本端点只产草稿，入库走既有 POST /api/skills 由用户确认）。
type skillDraft struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Instruction string `json:"instruction"`
}

// taskDistill POST /api/tasks/{id}/distill——沉淀为工作流技能草稿（REQ-643 T8）：前置=父任务
// （parent_id 空）＋有拆分计划＋已完成（整体确认后）。草稿取实际的阶段与门（task.plan）＋已落实
// 子任务形态（task 表实际行——标题/目标/每阶段 done 数/依赖），生成「适用判断/阶段/复杂度」三段正文；
// 机制不含场景知识，草稿只是这次走通的编排的如实记录。
func (s *Server) taskDistill(w http.ResponseWriter, r *http.Request) {
	task, err := s.Store.GetTask(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	if task.ParentID != "" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "只有父任务可以沉淀工作流技能（子任务是阶段的具体执行）"})
		return
	}
	plan, err := store.ParseStagePlan(task.Plan)
	if err != nil || plan == nil || !plan.Split || len(plan.Stages) == 0 {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "该任务没有分层路线图，无从沉淀（低复杂度单层任务不产生编排）"})
		return
	}
	if task.Status != store.TaskDone {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "任务完成后才可沉淀（整体确认之后的编排才值得固化为技能）"})
		return
	}
	children, err := s.Store.ListTasks(store.TaskFilter{ParentID: task.ID, TopLevel: false})
	if err != nil {
		writeErr(w, err)
		return
	}
	nodes := store.BuildPlanNodeViews(plan, children)
	nodeOf := map[string]*store.PlanNodeView{}
	for i := range nodes {
		if nodes[i].TaskID != "" {
			nodeOf[nodes[i].TaskID] = &nodes[i]
		}
	}
	byStage := map[int][]*store.Task{}
	for _, c := range children {
		byStage[c.StageNo] = append(byStage[c.StageNo], c)
	}
	var b strings.Builder
	b.WriteString("【出计划方法（由任务《" + task.Title + "》沉淀）】\n## 适用判断\n" + strings.TrimSpace(task.Description) + "\n## 阶段\n")
	for i, st := range plan.Stages {
		n := i + 1
		gate := "必须人工确认"
		if st.Gate == store.GateAuto {
			gate = "免确认（跑完即过）"
		}
		b.WriteString(fmt.Sprintf("%d. %s（门=%s）：%s\n", n, st.Name, st.Gate, gate))
		for _, c := range byStage[n] {
			goal := strings.TrimSpace(c.Description)
			if len([]rune(goal)) > 60 {
				goal = string([]rune(goal)[:60]) + "…"
			}
			b.WriteString(fmt.Sprintf("   - %s：%s", c.Title, goal))
			if v := nodeOf[c.ID]; v != nil && len(v.Deps) > 0 { // 依赖形态随草稿带出（REQ-654-e9bf）
				deps := make([]string, 0, len(v.Deps))
				for _, d := range v.Deps {
					deps = append(deps, d.Title)
				}
				b.WriteString("（依赖：" + strings.Join(deps, "、") + "）")
			}
			b.WriteString("\n")
		}
	}
	b.WriteString("## 复杂度\n")
	b.WriteString(fmt.Sprintf("本次实际拆 %d 阶段、%d 个子任务；类似规模参照此粒度，更简单的不拆（split=false），更复杂的在阶段边界再细化（已落实阶段不可改）。\n", len(plan.Stages), len(children)))
	draft := skillDraft{
		Name:        task.Title + " 工作流",
		Description: "由任务《" + task.Title + "》整体确认后沉淀的工作流技能——" + strings.TrimSpace(task.Description),
		Instruction: b.String(),
	}
	if len([]rune(draft.Description)) > 200 {
		draft.Description = string([]rune(draft.Description)[:200])
	}
	writeJSON(w, http.StatusOK, draft)
}
