package api

// REQ-654-e9bf/M462-e9bf 调度器单测（场景方案 §5.1 测试清单的接口层部分）：首批就绪集、跨阶段提前
// 开始、并发上限、受阻与跳过／仍然启动、整体确认收束、并发触发不重复落实、被用户停止的子任务不被
// 自动重启、未确认的计划不启动、老计划行为不变（非末阶段了结→唤醒编排器）。
// REQ-655-8c1b：任务详情带节点视图与生效上游（上下文回执）。
// 子任务启动走可控桩（记录启动并立即置进行中）——不依赖模型；唤醒编排器的用例走真实 detached
// 运行（无模型装配失败→run.error 补记→父任务回执等你·失败，轮询断言终态）。

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ontoagents/ontoagents/backend/internal/chat"
	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// schedFixture 最小 Server＋落了计划的父任务＋子任务启动桩。桩把启动的任务 id 记进 launched
// （并发安全）并立即置为进行中；观察器接线（子任务运行终态→调度器）。
func schedFixture(t *testing.T, plan *store.StagePlan) (*Server, func(method, url string, body any) (int, string, any), *store.Task, *store.Agent, *launchLog) {
	t.Helper()
	srv, mux := newTaskRunAPIClient(t)
	obs := chat.NewTaskRunObserver(srv.Store)
	srv.Chat.RunObservers = append(srv.Chat.RunObservers, obs)
	srv.wireTaskStageHooks(obs)
	launched := &launchLog{}
	srv.planLauncher = func(tk *store.Task) {
		launched.add(tk.ID)
		_, _, _ = srv.Store.ApplyTaskEvent(tk.ID, store.TaskEvent{Kind: store.EvStart}, store.ActorSystem, "")
	}
	agent, err := srv.Store.CreateAgent(&store.Agent{Name: "编排者-" + store.NewID()[:6]})
	if err != nil {
		t.Fatal(err)
	}
	eng, err := srv.Store.CreateEngineering(&store.Engineering{Name: "调度工程-" + store.NewID()[:6], DefaultAgentID: agent.ID})
	if err != nil {
		t.Fatal(err)
	}
	parent, err := srv.Store.CreateTask(&store.Task{EngineeringID: eng.ID, Title: "父任务", AssigneeID: agent.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Store.SetTaskPlan(parent.ID, plan); err != nil {
		t.Fatal(err)
	}
	return srv, func(method, url string, body any) (int, string, any) { return doJSON(t, mux, method, url, body) }, parent, agent, launched
}

// launchLog 启动记录（并发安全）。
type launchLog struct {
	mu   sync.Mutex
	ids  []string
	byID map[string]int
}

func (l *launchLog) add(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.byID == nil {
		l.byID = map[string]int{}
	}
	l.ids = append(l.ids, id)
	l.byID[id]++
}

func (l *launchLog) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.ids)
}

func (l *launchLog) times(id string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.byID[id]
}

// depPlanAPI 三阶段带依赖：设计 →（开发A、开发B，都依赖设计）→ 验收（依赖两个开发，免确认门）。
func depPlanAPI() *store.StagePlan {
	sub := func(id, title string, deps ...string) store.StageSubtask {
		return store.StageSubtask{ID: id, Title: title, Goal: "产出 " + title, Acceptance: []string{"有产出"}, DependsOn: deps}
	}
	return &store.StagePlan{Complexity: "high", Split: true, Stages: []store.StageGate{
		{Name: "设计", Gate: store.GateConfirm, Subtasks: []store.StageSubtask{sub("design", "设计说明")}},
		{Name: "开发", Gate: store.GateConfirm, Subtasks: []store.StageSubtask{sub("dev-a", "开发A", "design"), sub("dev-b", "开发B", "design")}},
		{Name: "验收", Gate: store.GateAuto, Subtasks: []store.StageSubtask{sub("verify", "验收", "dev-a", "dev-b")}},
	}}
}

// flatPlan 没写依赖的老式计划：阶段 1 两个子任务（逐个确认）、阶段 2 一个（免确认）。
func flatPlan() *store.StagePlan {
	sub := func(title string) store.StageSubtask {
		return store.StageSubtask{Title: title, Goal: "g", Acceptance: []string{"x"}}
	}
	return &store.StagePlan{Complexity: "high", Split: true, Stages: []store.StageGate{
		{Name: "一", Gate: store.GateConfirm, Subtasks: []store.StageSubtask{sub("a"), sub("b")}},
		{Name: "二", Gate: store.GateAuto, Subtasks: []store.StageSubtask{sub("c")}},
	}}
}

func mustStatus(t *testing.T, srv *Server, id, status, kind string) *store.Task {
	t.Helper()
	got, err := srv.Store.GetTask(id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != status || got.WaitingKind != kind {
		t.Fatalf("任务 %s 状态应为 %s/%s，实际 %s/%s", id, status, kind, got.Status, got.WaitingKind)
	}
	return got
}

// apply 对任务写一次状态机事件。
func apply(t *testing.T, srv *Server, id string, ev store.TaskEvent) {
	t.Helper()
	if _, _, err := srv.Store.ApplyTaskEvent(id, ev, store.ActorSystem, "r"); err != nil {
		t.Fatal(err)
	}
}

// finish 把一个进行中的子任务推到 done：运行完成→（人工门的）用户确认。
func finish(t *testing.T, srv *Server, id string) {
	t.Helper()
	apply(t, srv, id, store.TaskEvent{Kind: store.EvRunFinished, Reason: store.RunCompleted})
	cur, _ := srv.Store.GetTask(id)
	if cur.Status == store.TaskWaiting {
		if _, _, err := srv.Store.ApplyTaskEvent(id, store.TaskEvent{Kind: store.EvUserConfirm}, store.ActorUser, "r"); err != nil {
			t.Fatal(err)
		}
		srv.advancePlan(cur.ParentID, "test_confirm") // 确认端点同语义
	}
}

func childrenOf(t *testing.T, srv *Server, parentID string) []*store.Task {
	t.Helper()
	cs, err := srv.Store.ListTasks(store.TaskFilter{ParentID: parentID, TopLevel: false})
	if err != nil {
		t.Fatal(err)
	}
	return cs
}

func childByTitle(t *testing.T, srv *Server, parentID, title string) *store.Task {
	t.Helper()
	for _, c := range childrenOf(t, srv, parentID) {
		if c.Title == title {
			return c
		}
	}
	t.Fatalf("找不到子任务 %q", title)
	return nil
}

func TestPlanConfirmFirstReadySet(t *testing.T) {
	srv, do, parent, _, launched := schedFixture(t, depPlanAPI())
	code, _, body := do("POST", "/api/tasks/"+parent.ID+"/plan/confirm", nil)
	if code != 200 {
		t.Fatalf("确认应 200: %d %v", code, body)
	}
	// 首批就绪集只有「设计」；父任务进行中
	if m := body.(map[string]any); m["started"].(float64) != 1 || m["stage_no"].(float64) != 1 {
		t.Fatalf("确认回执失真: %v", body)
	}
	mustStatus(t, srv, parent.ID, store.TaskInProgress, "")
	if launched.count() != 1 {
		t.Fatalf("应只启动就绪的 1 个子任务: %d", launched.count())
	}
	design := childByTitle(t, srv, parent.ID, "设计说明")
	mustStatus(t, srv, design.ID, store.TaskInProgress, "")

	// 设计完成 → 两个开发同时就绪并启动（验收仍等两个开发）
	finish(t, srv, design.ID)
	if launched.count() != 3 {
		t.Fatalf("设计完成后应启动两个开发: %d", launched.count())
	}
	devA := childByTitle(t, srv, parent.ID, "开发A")
	devB := childByTitle(t, srv, parent.ID, "开发B")
	for _, id := range []string{devA.ID, devB.ID} {
		mustStatus(t, srv, id, store.TaskInProgress, "")
	}
	// 只完成一个开发 → 验收不启动
	finish(t, srv, devA.ID)
	if launched.count() != 3 {
		t.Fatalf("验收应等两个开发都完成: %d", launched.count())
	}
	// 第二个开发完成 → 验收启动；父任务仍在途
	finish(t, srv, devB.ID)
	if launched.count() != 4 {
		t.Fatalf("两个开发完成后应启动验收: %d", launched.count())
	}
	mustStatus(t, srv, parent.ID, store.TaskInProgress, "")
	// 验收完成（免确认门，运行完成即 done）→ 全部了结 → 整体确认
	verify := childByTitle(t, srv, parent.ID, "验收")
	apply(t, srv, verify.ID, store.TaskEvent{Kind: store.EvRunFinished, Reason: store.RunCompleted})
	srv.advancePlan(parent.ID, "test_terminal")
	mustStatus(t, srv, parent.ID, store.TaskWaiting, store.WaitDeliverable)
	// 整体确认 → 父任务已完成
	code, _, _ = do("POST", "/api/tasks/"+parent.ID+"/confirm", nil)
	if code != 200 {
		t.Fatalf("整体确认应 200: %d", code)
	}
	mustStatus(t, srv, parent.ID, store.TaskDone, "")
}

func TestPlanCrossStageEarlyStart(t *testing.T) {
	// 阶段 1：甲（长时间运行）、乙；阶段 2：丙（显式依赖乙）——乙完成后丙立即开始，不等甲
	plan := &store.StagePlan{Split: true, Stages: []store.StageGate{
		{Name: "一", Gate: store.GateConfirm, Subtasks: []store.StageSubtask{
			{ID: "a", Title: "甲", Goal: "g", Acceptance: []string{"x"}},
			{ID: "b", Title: "乙", Goal: "g", Acceptance: []string{"x"}},
		}},
		{Name: "二", Gate: store.GateConfirm, Subtasks: []store.StageSubtask{{ID: "c", Title: "丙", Goal: "g", Acceptance: []string{"x"}, DependsOn: []string{"b"}}}},
	}}
	srv, do, parent, _, launched := schedFixture(t, plan)
	if code, _, body := do("POST", "/api/tasks/"+parent.ID+"/plan/confirm", nil); code != 200 {
		t.Fatalf("确认应 200: %d %v", code, body)
	}
	if launched.count() != 2 {
		t.Fatalf("首批应启动甲乙: %d", launched.count())
	}
	b := childByTitle(t, srv, parent.ID, "乙")
	finish(t, srv, b.ID)
	if launched.count() != 3 {
		t.Fatalf("乙完成后丙应跨阶段提前开始: %d", launched.count())
	}
	mustStatus(t, srv, childByTitle(t, srv, parent.ID, "丙").ID, store.TaskInProgress, "")
	// 阶段视图：三个节点都在（含落实前就在的丙）
	_, _, body := do("GET", "/api/tasks/"+parent.ID+"/children", nil)
	raw, _ := json.Marshal(body)
	var resp struct {
		Groups []struct {
			StageNo int                  `json:"stage_no"`
			Nodes   []store.PlanNodeView `json:"nodes"`
		} `json:"groups"`
		Nodes []store.PlanNodeView `json:"nodes"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Groups) != 2 || len(resp.Groups[1].Nodes) != 1 || resp.Groups[1].Nodes[0].State != store.NodeProgress || len(resp.Nodes) != 3 {
		t.Fatalf("阶段视图节点失真: %s", raw)
	}
}

func TestPlanConcurrencyCap(t *testing.T) {
	subs := make([]store.StageSubtask, 0, 6)
	for i := 0; i < 6; i++ {
		subs = append(subs, store.StageSubtask{Title: strings.Repeat("子", i+1), Goal: "g", Acceptance: []string{"x"}})
	}
	srv, do, parent, _, launched := schedFixture(t, &store.StagePlan{Split: true, Stages: []store.StageGate{{Name: "并行", Gate: store.GateAuto, Subtasks: subs}}})
	if code, _, body := do("POST", "/api/tasks/"+parent.ID+"/plan/confirm", nil); code != 200 {
		t.Fatalf("确认应 200: %d %v", code, body)
	}
	if launched.count() != planConcurrencyCap {
		t.Fatalf("同时运行应受上限 %d 约束: %d", planConcurrencyCap, launched.count())
	}
	// 一个完成 → 空出额度，下一个启动
	first := childrenOf(t, srv, parent.ID)[0]
	apply(t, srv, first.ID, store.TaskEvent{Kind: store.EvRunFinished, Reason: store.RunCompleted})
	srv.advancePlan(parent.ID, "test")
	if launched.count() != planConcurrencyCap+1 {
		t.Fatalf("完成后应补启下一个: %d", launched.count())
	}
}

func TestPlanBlockedResolveAndComplete(t *testing.T) {
	srv, do, parent, _, launched := schedFixture(t, depPlanAPI())
	do("POST", "/api/tasks/"+parent.ID+"/plan/confirm", nil)
	design := childByTitle(t, srv, parent.ID, "设计说明")
	// 已落实的子任务不能跳过（走取消）
	if code, _, _ := do("POST", "/api/tasks/"+parent.ID+"/plan/nodes/design/resolve", map[string]any{"action": "skip"}); code != 409 {
		t.Fatalf("已落实节点跳过应 409: %d", code)
	}
	// 取消设计 → 两个开发受阻；父任务转等你交人处理
	if code, _, body := do("POST", "/api/tasks/"+design.ID+"/cancel", nil); code != 200 {
		t.Fatalf("取消应 200: %d %v", code, body)
	}
	mustStatus(t, srv, parent.ID, store.TaskWaiting, store.WaitQuestion)
	if launched.count() != 1 {
		t.Fatalf("受阻的子任务不应启动: %d", launched.count())
	}
	// 处置校验：未受阻的节点不能「仍然启动」、不存在的节点 404、非法动作 400
	if code, _, _ := do("POST", "/api/tasks/"+parent.ID+"/plan/nodes/verify/resolve", map[string]any{"action": "launch"}); code != 409 {
		t.Fatalf("未受阻节点「仍然启动」应 409: %d", code)
	}
	if code, _, _ := do("POST", "/api/tasks/"+parent.ID+"/plan/nodes/ghost/resolve", map[string]any{"action": "skip"}); code != 404 {
		t.Fatalf("不存在的节点应 404: %d", code)
	}
	if code, _, _ := do("POST", "/api/tasks/"+parent.ID+"/plan/nodes/dev-a/resolve", map[string]any{"action": "nope"}); code != 400 {
		t.Fatalf("非法动作应 400: %d", code)
	}
	// 跳过开发B → 计为终态；开发A 仍受阻
	if code, _, body := do("POST", "/api/tasks/"+parent.ID+"/plan/nodes/dev-b/resolve", map[string]any{"action": "skip"}); code != 200 {
		t.Fatalf("跳过应 200: %d %v", code, body)
	}
	mustStatus(t, srv, parent.ID, store.TaskWaiting, store.WaitQuestion)
	// 开发A「仍然启动」→ 落实并启动；父任务回进行中
	if code, _, body := do("POST", "/api/tasks/"+parent.ID+"/plan/nodes/dev-a/resolve", map[string]any{"action": "launch"}); code != 200 {
		t.Fatalf("仍然启动应 200: %d %v", code, body)
	}
	devA := childByTitle(t, srv, parent.ID, "开发A")
	mustStatus(t, srv, devA.ID, store.TaskInProgress, "")
	mustStatus(t, srv, parent.ID, store.TaskInProgress, "")
	// 开发A 完成 → 验收因依赖「开发B」被跳过而受阻
	finish(t, srv, devA.ID)
	mustStatus(t, srv, parent.ID, store.TaskWaiting, store.WaitQuestion)
	// 跳过验收 → 全部了结 → 整体确认（跳过不阻塞整体确认）
	if code, _, body := do("POST", "/api/tasks/"+parent.ID+"/plan/nodes/verify/resolve", map[string]any{"action": "skip"}); code != 200 {
		t.Fatalf("跳过验收应 200: %d %v", code, body)
	}
	mustStatus(t, srv, parent.ID, store.TaskWaiting, store.WaitDeliverable)
	// 阶段视图：受阻原因与跳过状态如实
	_, _, body := do("GET", "/api/tasks/"+parent.ID+"/children", nil)
	raw, _ := json.Marshal(body)
	var resp struct {
		Nodes []store.PlanNodeView `json:"nodes"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatal(err)
	}
	states := map[string]string{}
	for _, n := range resp.Nodes {
		states[n.ID] = n.State
	}
	if states["design"] != store.NodeCancelled || states["dev-b"] != store.NodeSkipped || states["verify"] != store.NodeSkipped {
		t.Fatalf("节点状态失真: %v", states)
	}
}

func TestPlanStoppedSubtaskNotAutoRestarted(t *testing.T) {
	srv, do, parent, _, launched := schedFixture(t, flatPlan())
	do("POST", "/api/tasks/"+parent.ID+"/plan/confirm", nil)
	if launched.count() != 2 {
		t.Fatalf("老式计划确认应启动第一阶段两个子任务: %d", launched.count())
	}
	a, b := childrenOf(t, srv, parent.ID)[0], childrenOf(t, srv, parent.ID)[1]
	// 用户停止 a（运行终态 stopped → 待开始）；b 完成 → 调度推进，但 a 不被自动重启
	apply(t, srv, a.ID, store.TaskEvent{Kind: store.EvRunFinished, Reason: store.RunStopped})
	mustStatus(t, srv, a.ID, store.TaskTodo, "")
	finish(t, srv, b.ID)
	if launched.count() != 2 || launched.times(a.ID) != 1 {
		t.Fatalf("被用户停止的子任务不应被自动重启: 总启动 %d，a 启动 %d 次", launched.count(), launched.times(a.ID))
	}
}

func TestPlanConcurrentAdvanceNoDuplicate(t *testing.T) {
	srv, _, parent, _, launched := schedFixture(t, depPlanAPI())
	if _, applied, err := srv.Store.CommitTaskTransition(parent, store.TaskInProgress, "", "plan_confirmed", store.ActorUser, ""); err != nil || !applied {
		t.Fatalf("父任务转进行中失败: %v", err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ { // 多个子任务同时到终态＝并发触发推进
		wg.Add(1)
		go func() {
			defer wg.Done()
			srv.advancePlan(parent.ID, "concurrent")
		}()
	}
	wg.Wait()
	if launched.count() != 1 || launched.times(childrenOf(t, srv, parent.ID)[0].ID) != 1 {
		t.Fatalf("并发触发不应重复落实: 总启动 %d", launched.count())
	}
	if n := len(childrenOf(t, srv, parent.ID)); n != 1 {
		t.Fatalf("只应落实一个子任务行: %d", n)
	}
}

func TestPlanUnconfirmedNotLaunched(t *testing.T) {
	srv, _, parent, _, launched := schedFixture(t, depPlanAPI())
	// 计划已提交、待确认：推进只上卷，不落实
	apply(t, srv, parent.ID, store.TaskEvent{Kind: store.EvSuspended, Wait: store.WaitDecision})
	srv.advancePlan(parent.ID, "test")
	if launched.count() != 0 || len(childrenOf(t, srv, parent.ID)) != 0 {
		t.Fatalf("路线图未确认时不应落实: 启动 %d", launched.count())
	}
	mustStatus(t, srv, parent.ID, store.TaskWaiting, store.WaitDecision)
}

func TestPlanConfirmRejectsBadAssignee(t *testing.T) {
	srv, do, parent, _, _ := schedFixture(t, depPlanAPI())
	// 修订计划里指派了不存在的负责人 → 400，不落实
	p2, err := srv.Store.CreateTask(&store.Task{EngineeringID: parent.EngineeringID, Title: "另一父任务", AssigneeID: parent.AssigneeID})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Store.SetTaskPlan(p2.ID, depPlanAPI()); err != nil {
		t.Fatal(err)
	}
	rev := depPlanAPI()
	rev.Stages[0].Subtasks[0].AssigneeID = "ghost-agent"
	if code, _, body := do("POST", "/api/tasks/"+p2.ID+"/plan/confirm", map[string]any{"plan": rev}); code != 400 {
		t.Fatalf("负责人不存在应 400: %d %v", code, body)
	}
	if len(childrenOf(t, srv, p2.ID)) != 0 {
		t.Fatal("校验失败不应落实子任务")
	}
	// 修订计划的依赖成环 → 400
	rev = depPlanAPI()
	rev.Stages[1].Subtasks[0].DependsOn = []string{"dev-b"}
	rev.Stages[1].Subtasks[1].DependsOn = []string{"dev-a"}
	if code, _, _ := do("POST", "/api/tasks/"+p2.ID+"/plan/confirm", map[string]any{"plan": rev}); code != 400 {
		t.Fatalf("成环依赖应 400: %d", code)
	}
	// 合法修订（改标题、指派真实智能体）→ 生效
	dev, err := srv.Store.CreateAgent(&store.Agent{Name: "开发角色-" + store.NewID()[:6]})
	if err != nil {
		t.Fatal(err)
	}
	rev = depPlanAPI()
	rev.Stages[0].Subtasks[0].Title = "修订后的设计"
	rev.Stages[1].Subtasks[0].AssigneeID = dev.ID
	if code, _, body := do("POST", "/api/tasks/"+p2.ID+"/plan/confirm", map[string]any{"plan": rev}); code != 200 {
		t.Fatalf("合法修订应 200: %d %v", code, body)
	}
	design := childByTitle(t, srv, p2.ID, "修订后的设计")
	saved, _ := store.ParseStagePlan(func() *store.Task { p, _ := srv.Store.GetTask(p2.ID); return p }().Plan)
	if saved.Stages[1].Subtasks[0].AssigneeID != dev.ID {
		t.Fatalf("修订计划的负责人应落库: %+v", saved.Stages[1].Subtasks[0])
	}
	// 下游按修订后的负责人落实
	finish(t, srv, design.ID)
	devA := childByTitle(t, srv, p2.ID, "开发A")
	if devA.AssigneeID != dev.ID || devA.AssigneeType != store.AssigneeAgent {
		t.Fatalf("子任务应带上计划里的负责人: %+v", devA)
	}
}

func TestPlanLegacyWakeOrchestrator(t *testing.T) {
	// 滚动填实（第二阶段留空）：第一阶段全部完成 → 唤醒编排器落实第二阶段
	// （真实 detached 运行：无模型→回执等你·失败）
	plan := &store.StagePlan{Split: true, Stages: []store.StageGate{
		{Name: "一", Gate: store.GateConfirm, Subtasks: []store.StageSubtask{
			{Title: "a", Goal: "g", Acceptance: []string{"x"}}, {Title: "b", Goal: "g", Acceptance: []string{"x"}},
		}},
		{Name: "二", Gate: store.GateAuto},
	}}
	srv, _, parent, _, _ := schedFixture(t, plan)
	srv.planLauncher = nil // 本用例走真实启动路径
	conv, err := srv.Store.CreateConversation(&store.Conversation{Scope: "agent", AgentID: &parent.AssigneeID, Title: parent.Title})
	if err != nil {
		t.Fatal(err)
	}
	if _, bound, err := srv.Store.BindTaskConversation(parent.ID, conv.ID); err != nil || !bound {
		t.Fatalf("绑定失败: %v", err)
	}
	if _, _, err := srv.Store.CommitTaskTransition(parent, store.TaskInProgress, "", "plan_confirmed", store.ActorUser, ""); err != nil {
		t.Fatal(err)
	}
	// 直接按计划落实第一阶段（模拟已落实），把两个子任务推到 done
	subs, err := srv.Store.FulfilPlanStage(parent, 1, plan.Stages[0].Subtasks, store.GateConfirm)
	if err != nil || len(subs) != 2 {
		t.Fatalf("落实第一阶段失败: %v", err)
	}
	for _, s := range subs {
		apply(t, srv, s.ID, store.TaskEvent{Kind: store.EvStart})
	}
	srv.advancePlan(parent.ID, "test")
	// 第二阶段还没有子任务，但第一阶段未了结 → 不唤醒
	if got, _ := srv.Store.GetTask(parent.ID); got.WakeCount != 0 {
		t.Fatalf("第一阶段未完成不应唤醒: %d", got.WakeCount)
	}
	for i, s := range subs {
		apply(t, srv, s.ID, store.TaskEvent{Kind: store.EvRunFinished, Reason: store.RunCompleted})
		if _, _, err := srv.Store.ApplyTaskEvent(s.ID, store.TaskEvent{Kind: store.EvUserConfirm}, store.ActorUser, "r"); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			srv.advancePlan(parent.ID, "test")
			if got, _ := srv.Store.GetTask(parent.ID); got.WakeCount != 0 {
				t.Fatalf("还有一个子任务未确认时不应唤醒: %d", got.WakeCount)
			}
		}
	}
	srv.advancePlan(parent.ID, "test")
	if got, _ := srv.Store.GetTask(parent.ID); got.WakeCount != 1 {
		t.Fatalf("第一阶段全部完成后应唤醒编排器（计数 +1）: %d", got.WakeCount)
	}
	// 唤醒的 detached 运行失败 → 父任务回执等你·失败（轮询终态后再结束，避免用例收尾与 goroutine 竞争）
	deadline := time.Now().Add(5 * time.Second)
	for {
		if got, _ := srv.Store.GetTask(parent.ID); got.Status == store.TaskWaiting && got.WaitingKind == store.WaitFailed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("唤醒应发起编排器运行: %+v", parent)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestGetTaskSubtaskNodeAndUpstream(t *testing.T) {
	srv, do, parent, _, _ := schedFixture(t, depPlanAPI())
	do("POST", "/api/tasks/"+parent.ID+"/plan/confirm", nil)
	design := childByTitle(t, srv, parent.ID, "设计说明")
	finish(t, srv, design.ID)
	devB := childByTitle(t, srv, parent.ID, "开发B")
	_, _, body := do("GET", "/api/tasks/"+devB.ID, nil)
	raw, _ := json.Marshal(body)
	var d struct {
		Node    *store.PlanNodeView `json:"node"`
		Context struct {
			Upstream []taskUpstreamRef `json:"upstream"`
		} `json:"context"`
	}
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	if d.Node == nil || d.Node.ID != "dev-b" || len(d.Node.Deps) != 1 || !d.Node.Deps[0].Done || d.Node.Deps[0].State != store.NodeDone {
		t.Fatalf("子任务详情应带节点视图（依赖完成情况）: %s", raw)
	}
	if len(d.Context.Upstream) != 1 || d.Context.Upstream[0].NodeID != "design" || d.Context.Upstream[0].State != store.NodeDone {
		t.Fatalf("上下文回执应带生效上游: %s", raw)
	}
	// 顶层任务：不带节点
	_, _, body = do("GET", "/api/tasks/"+parent.ID, nil)
	if raw, _ := json.Marshal(body); strings.Contains(string(raw), `"node"`) {
		t.Fatalf("顶层任务不应带节点视图: %s", raw)
	}
}
