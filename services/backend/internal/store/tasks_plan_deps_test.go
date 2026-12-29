package store

// REQ-654-e9bf/M462-e9bf 任务依赖调度单测（场景方案 §5.1 测试清单的存储层部分）＋
// REQ-655-8c1b/M463-8c1b 依赖产物流（上游交付摘要）＋REQ-661-4ae7/M469-4ae7 工程默认团队。

import (
	"strings"
	"testing"
)

// depFixture 工程＋编排者智能体＋落了计划的父任务。
func depFixture(t *testing.T, st *Store, plan *StagePlan) (*Task, *Agent, *Engineering) {
	t.Helper()
	agent, err := st.CreateAgent(&Agent{Name: "编排者-" + NewID()[:8]})
	if err != nil {
		t.Fatal(err)
	}
	eng, err := st.CreateEngineering(&Engineering{Name: "依赖工程-" + NewID()[:8], DefaultAgentID: agent.ID})
	if err != nil {
		t.Fatal(err)
	}
	parent, err := st.CreateTask(&Task{EngineeringID: eng.ID, Title: "父任务", AssigneeID: agent.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetTaskPlan(parent.ID, plan); err != nil {
		t.Fatal(err)
	}
	return parent, agent, eng
}

// depPlan 三阶段带依赖：阶段 1「设计」；阶段 2 两个开发（都依赖 design）；阶段 3「验收」（依赖两个开发）。
func depPlan() *StagePlan {
	sub := func(id, title string, deps ...string) StageSubtask {
		return StageSubtask{ID: id, Title: title, Goal: "产出 " + title, Acceptance: []string{"有产出"}, DependsOn: deps}
	}
	return &StagePlan{Complexity: "high", Split: true, Stages: []StageGate{
		{Name: "设计", Gate: GateConfirm, Subtasks: []StageSubtask{sub("design", "设计说明")}},
		{Name: "开发", Gate: GateConfirm, Subtasks: []StageSubtask{sub("dev-a", "开发A", "design"), sub("dev-b", "开发B", "design")}},
		{Name: "验收", Gate: GateAuto, Subtasks: []StageSubtask{sub("verify", "验收", "dev-a", "dev-b")}},
	}}
}

// twoStageNoDeps 没写依赖的两阶段（存量式计划）：阶段 1 两个节点、阶段 2 一个节点。
func twoStageNoDeps() *StagePlan {
	sub := func(title string) StageSubtask {
		return StageSubtask{Title: title, Goal: "g", Acceptance: []string{"x"}}
	}
	return &StagePlan{Split: true, Stages: []StageGate{
		{Name: "一", Gate: GateConfirm, Subtasks: []StageSubtask{sub("a"), sub("b")}},
		{Name: "二", Gate: GateConfirm, Subtasks: []StageSubtask{sub("c")}},
	}}
}

func savedPlan(t *testing.T, st *Store, parentID string) *StagePlan {
	t.Helper()
	latest, err := st.GetTask(parentID)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := ParseStagePlan(latest.Plan)
	if err != nil || plan == nil {
		t.Fatalf("计划解析失败: %v", err)
	}
	return plan
}

func nodeByID(nodes []PlanNodeView, id string) *PlanNodeView {
	for i := range nodes {
		if nodes[i].ID == id {
			return &nodes[i]
		}
	}
	return nil
}

func mark(t *testing.T, st *Store, taskID string, ev TaskEvent) {
	t.Helper()
	if _, _, err := st.ApplyTaskEvent(taskID, ev, ActorSystem, "r"); err != nil {
		t.Fatal(err)
	}
}

func doneNode(t *testing.T, st *Store, taskID string) {
	t.Helper()
	mark(t, st, taskID, TaskEvent{Kind: EvStart})
	mark(t, st, taskID, TaskEvent{Kind: EvRunFinished, Reason: RunCompleted})
	mark(t, st, taskID, TaskEvent{Kind: EvUserConfirm})
}

func TestPlanDependencyValidation(t *testing.T) {
	// 合法：跨阶段向前依赖
	if err := ValidatePlan(depPlan()); err != nil {
		t.Fatalf("带依赖的合法计划不应报错: %v", err)
	}
	cases := []struct {
		name string
		mut  func(p *StagePlan)
		want string
	}{
		{"标识重复", func(p *StagePlan) { p.Stages[1].Subtasks[1].ID = "dev-a" }, "重复"},
		{"依赖不存在", func(p *StagePlan) { p.Stages[1].Subtasks[0].DependsOn = []string{"nope"} }, "不存在"},
		{"依赖后面的阶段", func(p *StagePlan) { p.Stages[0].Subtasks[0].DependsOn = []string{"dev-a"} }, "后面阶段"},
		{"同阶段成环", func(p *StagePlan) {
			p.Stages[1].Subtasks[0].DependsOn = []string{"dev-b"}
			p.Stages[1].Subtasks[1].DependsOn = []string{"dev-a"}
		}, "成环"},
		{"自依赖", func(p *StagePlan) { p.Stages[0].Subtasks[0].DependsOn = []string{"design"} }, "成环"},
		{"依赖含空标识", func(p *StagePlan) { p.Stages[1].Subtasks[0].DependsOn = []string{" "} }, "空标识"},
		{"负责人类型非法", func(p *StagePlan) { p.Stages[1].Subtasks[0].AssigneeType = "robot" }, "负责人类型"},
	}
	for _, c := range cases {
		p := depPlan()
		c.mut(p)
		err := ValidatePlan(p)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s：应报含 %q 的错误，得到 %v", c.name, c.want, err)
		}
	}
	// 显式标识撞上另一个节点的缺省标识 → 重复
	dup := twoStageNoDeps()
	dup.Stages[0].Subtasks[0].ID = "s1n2"
	if err := ValidatePlan(dup); err == nil || !strings.Contains(err.Error(), "重复") {
		t.Fatalf("撞缺省标识应报重复: %v", err)
	}
	// 没填标识：缺省标识可直接被依赖引用
	p := twoStageNoDeps()
	p.Stages[1].Subtasks[0].DependsOn = []string{"s1n1"}
	if err := ValidatePlan(p); err != nil {
		t.Fatalf("缺省标识依赖应合法: %v", err)
	}
	if !NormalizePlan(p) || p.Stages[0].Subtasks[0].ID != "s1n1" || p.Stages[1].Subtasks[0].ID != "s2n1" {
		t.Fatalf("NormalizePlan 应补缺省标识: %+v", p.Stages)
	}
	if NormalizePlan(p) {
		t.Fatal("已有标识时 NormalizePlan 不应再报改动")
	}
}

func TestBuildPlanNodeViewsReadiness(t *testing.T) {
	st := newEngineeringTestStore(t)
	parent, _, _ := depFixture(t, st, depPlan())
	// 阶段 1 即就绪；带依赖的节点等依赖完成（可跨阶段提前开始）
	views := BuildPlanNodeViews(depPlan(), nil)
	if v := nodeByID(views, "design"); v == nil || v.State != NodePending || !v.Ready {
		t.Fatalf("第一阶段节点应未落实且就绪: %+v", v)
	}
	if v := nodeByID(views, "dev-a"); v.State != NodePending || v.Ready || !strings.Contains(v.Waiting, "等待依赖完成") {
		t.Fatalf("依赖未完成的节点不应就绪: %+v", v)
	}
	// 落实 design 与 dev-a 并完成 → dev-b 就绪（上一阶段的验收还没轮到，不受阶段顺序限制）
	created, err := st.FulfilPlanNodes(parent.ID, depPlan(), []PlanNodeRef{{Stage: 0, Index: 0}, {Stage: 1, Index: 0}})
	if err != nil || len(created) != 2 {
		t.Fatalf("落实两个节点失败: n=%d err=%v", len(created), err)
	}
	doneNode(t, st, created[0].ID)
	children, _ := st.ListTasks(TaskFilter{ParentID: parent.ID, TopLevel: false})
	views = BuildPlanNodeViews(savedPlan(t, st, parent.ID), children)
	if v := nodeByID(views, "dev-b"); !v.Ready {
		t.Fatalf("依赖完成后应就绪: %+v", v)
	}
	if v := nodeByID(views, "verify"); v.Ready {
		t.Fatalf("验收应等两个开发都完成: %+v", v)
	}

	// 没写依赖的节点：等上一阶段全部了结；取消计为已了结（隐式屏障不被取消的节点卡住）
	np, _, _ := depFixture(t, st, twoStageNoDeps())
	rowA, err := st.CreateTask(&Task{EngineeringID: np.EngineeringID, Title: "a", AssigneeID: np.AssigneeID, ParentID: np.ID, StageNo: 1, Position: 0})
	if err != nil {
		t.Fatal(err)
	}
	rowB, err := st.CreateTask(&Task{EngineeringID: np.EngineeringID, Title: "b", AssigneeID: np.AssigneeID, ParentID: np.ID, StageNo: 1, Position: 1})
	if err != nil {
		t.Fatal(err)
	}
	views = BuildPlanNodeViews(twoStageNoDeps(), []*Task{rowA, rowB})
	if v := nodeByID(views, "s1n1"); v.State != NodeTodo || v.TaskID != rowA.ID || !v.Launched {
		t.Fatalf("存量计划应按位置对应任务行: %+v", v)
	}
	if v := nodeByID(views, "s2n1"); v.Ready || !strings.Contains(v.Waiting, "0/2") {
		t.Fatalf("上一阶段未了结时不应就绪: %+v", v)
	}
	doneNode(t, st, rowA.ID)
	mark(t, st, rowB.ID, TaskEvent{Kind: EvUserCancel})
	latestRows, _ := st.ListTasks(TaskFilter{ParentID: np.ID, TopLevel: false})
	views = BuildPlanNodeViews(twoStageNoDeps(), latestRows)
	if v := nodeByID(views, "s2n1"); !v.Ready {
		t.Fatalf("上一阶段全部了结（含取消）后应就绪: %+v", v)
	}
}

func TestPlanNodesBlockedSkipAndLegacy(t *testing.T) {
	st := newEngineeringTestStore(t)
	parent, _, _ := depFixture(t, st, depPlan())
	created, err := st.FulfilPlanNodes(parent.ID, depPlan(), []PlanNodeRef{{Stage: 0, Index: 0}, {Stage: 1, Index: 0}})
	if err != nil {
		t.Fatal(err)
	}
	// 落实回写：任务 id＋启动标记；父任务阶段指针抬到所落实的最高阶段
	latest, _ := st.GetTask(parent.ID)
	saved, _ := ParseStagePlan(latest.Plan)
	if saved.Stages[0].Subtasks[0].TaskID != created[0].ID || !saved.Stages[0].Subtasks[0].Launched ||
		saved.Stages[1].Subtasks[0].TaskID != created[1].ID || !saved.Stages[1].Subtasks[0].Launched {
		t.Fatalf("落实应把任务 id 与启动标记回写计划: %s", string(latest.Plan))
	}
	if latest.StageNo != 2 {
		t.Fatalf("父任务阶段指针应抬到 2: %d", latest.StageNo)
	}
	// 重复落实同一节点 → 报错，不再建行
	if _, err := st.FulfilPlanNodes(parent.ID, saved, []PlanNodeRef{{Stage: 0, Index: 0}}); err == nil {
		t.Fatal("已落实节点再次落实应报错")
	}
	children := func() []*Task {
		cs, _ := st.ListTasks(TaskFilter{ParentID: parent.ID, TopLevel: false})
		return cs
	}

	// design 取消 → dev-b 受阻（显式依赖）；dev-a 已落实不受影响；verify 等依赖
	mark(t, st, created[0].ID, TaskEvent{Kind: EvUserCancel})
	views := BuildPlanNodeViews(savedPlan(t, st, parent.ID), children())
	if v := nodeByID(views, "dev-b"); v.State != NodeBlocked || !strings.Contains(v.Blocked, "已取消") || v.Ready {
		t.Fatalf("上游取消后显式依赖的节点应受阻: %+v", v)
	}
	if v := nodeByID(views, "dev-a"); v.State != NodeTodo {
		t.Fatalf("已落实节点沿任务行状态: %+v", v)
	}
	if v := nodeByID(views, "verify"); v.Ready || len(v.Deps) != 2 {
		t.Fatalf("验收应等两个开发: %+v", v)
	}
	// 跳过受阻节点 → 计为终态
	if err := st.SetPlanNodeSkipped(parent.ID, "dev-b", true); err != nil {
		t.Fatal(err)
	}
	views = BuildPlanNodeViews(savedPlan(t, st, parent.ID), children())
	if v := nodeByID(views, "dev-b"); v.State != NodeSkipped || !v.NodeSettled() {
		t.Fatalf("跳过的节点应计为终态: %+v", v)
	}
	if v := nodeByID(views, "verify"); !strings.Contains(v.Blocked, "已跳过") {
		t.Fatalf("依赖被跳过的节点应受阻: %+v", v)
	}
	// 已落实节点不能跳过；不存在的节点报错；撤销跳过回到受阻
	if err := st.SetPlanNodeSkipped(parent.ID, "dev-a", true); err == nil {
		t.Fatal("已落实节点不应允许跳过")
	}
	if err := st.SetPlanNodeSkipped(parent.ID, "ghost", true); err == nil {
		t.Fatal("不存在的节点应报错")
	}
	if err := st.SetPlanNodeSkipped(parent.ID, "dev-b", false); err != nil {
		t.Fatal(err)
	}
	views = BuildPlanNodeViews(savedPlan(t, st, parent.ID), children())
	if v := nodeByID(views, "dev-b"); v.State != NodeBlocked {
		t.Fatalf("撤销跳过后应回到受阻: %+v", v)
	}

	// 存量形态（落实不回写任务 id）：任务行被删 → 多出的节点视同已取消，不重新落实；任务行多于节点补游离节点
	legacyPlan := &StagePlan{Split: true, Stages: []StageGate{
		{Name: "一", Gate: GateConfirm, Subtasks: []StageSubtask{{Title: "a", Goal: "g", Acceptance: []string{"x"}}, {Title: "b", Goal: "g", Acceptance: []string{"x"}}}},
	}}
	lp, _, _ := depFixture(t, st, legacyPlan)
	only, err := st.CreateTask(&Task{EngineeringID: lp.EngineeringID, Title: "a", AssigneeID: lp.AssigneeID, ParentID: lp.ID, StageNo: 1, Position: 0})
	if err != nil {
		t.Fatal(err)
	}
	extra, err := st.CreateTask(&Task{EngineeringID: lp.EngineeringID, Title: "多出的行", AssigneeID: lp.AssigneeID, ParentID: lp.ID, StageNo: 2, Position: 0})
	if err != nil {
		t.Fatal(err)
	}
	views = BuildPlanNodeViews(savedPlan(t, st, lp.ID), []*Task{only, extra})
	if v := nodeByID(views, "s1n1"); v.TaskID != only.ID || !v.Launched {
		t.Fatalf("存量节点应按位置对应: %+v", v)
	}
	if v := nodeByID(views, "s1n2"); v.State != NodeCancelled || v.Ready {
		t.Fatalf("存量阶段里对不上任务行的节点应视同已取消: %+v", v)
	}
	if v := nodeByID(views, "row:"+extra.ID); v == nil || v.Task == nil {
		t.Fatalf("多出的任务行应补成游离节点: %+v", views)
	}
}

func TestFulfilPlanNodesAssigneeAndGate(t *testing.T) {
	st := newEngineeringTestStore(t)
	orch, _ := st.CreateAgent(&Agent{Name: "编排者"})
	dev, _ := st.CreateAgent(&Agent{Name: "开发角色"})
	team, _ := st.CreateProject(&Project{Name: "研发团队"})
	eng, _ := st.CreateEngineering(&Engineering{Name: "指派工程", DefaultAgentID: orch.ID})
	parent, _ := st.CreateTask(&Task{EngineeringID: eng.ID, Title: "父任务", AssigneeID: orch.ID, WorkDir: "D:/repo"})
	plan := &StagePlan{Split: true, Stages: []StageGate{
		{Name: "开发", Gate: GateConfirm, Subtasks: []StageSubtask{
			{Title: "继承负责人", Goal: "g", Acceptance: []string{"x"}},
			{Title: "点名智能体", Goal: "g", Acceptance: []string{"x"}, AssigneeType: AssigneeAgent, AssigneeID: dev.ID},
			{Title: "交给团队", Goal: "g", Acceptance: []string{"x"}, AssigneeType: AssigneeProject, AssigneeID: team.ID},
			{Title: "免确认", Goal: "g", Acceptance: []string{"x"}, DependsOn: []string{"s1n1"}},
		}},
		{Name: "收尾", Gate: GateAuto, Subtasks: []StageSubtask{{Title: "tail", Goal: "g", Acceptance: []string{"x"}}}},
	}}
	if err := st.SetTaskPlan(parent.ID, plan); err != nil {
		t.Fatal(err)
	}
	created, err := st.FulfilPlanNodes(parent.ID, savedPlan(t, st, parent.ID),
		[]PlanNodeRef{{Stage: 0, Index: 0}, {Stage: 0, Index: 1}, {Stage: 0, Index: 2}, {Stage: 0, Index: 3}, {Stage: 1, Index: 0}})
	if err != nil || len(created) != 5 {
		t.Fatalf("落实失败: n=%d err=%v", len(created), err)
	}
	if created[0].AssigneeType != AssigneeAgent || created[0].AssigneeID != orch.ID || created[0].WorkDir != "D:/repo" {
		t.Fatalf("未指派的节点应继承父任务负责人与目录: %+v", created[0])
	}
	if created[1].AssigneeID != dev.ID || created[1].AssigneeType != AssigneeAgent {
		t.Fatalf("点名智能体失真: %+v", created[1])
	}
	if created[2].AssigneeType != AssigneeProject || created[2].AssigneeID != team.ID {
		t.Fatalf("指派团队失真: %+v", created[2])
	}
	if created[0].ConfirmMode != ConfirmManual || created[4].ConfirmMode != ConfirmAuto || created[4].StageNo != 2 {
		t.Fatalf("门应按阶段取: %+v %+v", created[0], created[4])
	}
	if created[3].Position != 3 {
		t.Fatalf("阶段内序应落 position: %+v", created[3])
	}
}

func TestUpstreamDeliverables(t *testing.T) {
	st := newEngineeringTestStore(t)
	parent, _, _ := depFixture(t, st, depPlan())
	created, err := st.FulfilPlanNodes(parent.ID, depPlan(), []PlanNodeRef{{Stage: 0, Index: 0}, {Stage: 1, Index: 1}})
	if err != nil {
		t.Fatal(err)
	}
	design, devB := created[0], created[1]
	// 上游未完成 → 不注入
	node, all, err := st.TaskPlanNode(devB)
	if err != nil || node == nil || len(node.Upstream) != 1 || node.Upstream[0] != "design" {
		t.Fatalf("取节点视图失败: %v %+v", err, node)
	}
	if items := UpstreamDeliverables(all, node); len(items) != 0 {
		t.Fatalf("上游未完成不应注入: %+v", items)
	}
	// 上游完成但没有交付卡 → 只给标题
	doneNode(t, st, design.ID)
	node, all, _ = st.TaskPlanNode(devB)
	items := UpstreamDeliverables(all, node)
	if len(items) != 1 || items[0].Summary != "" || items[0].Title != "设计说明" {
		t.Fatalf("无交付卡的已完成上游应只给标题: %+v", items)
	}
	// 有交付卡 → 摘要与产物路径（指针）
	_ = st.SetTaskDeliverable(design.ID, map[string]any{"run_id": "r", "summary": "设计说明摘要",
		"artifacts": []map[string]any{{"name": "design.md", "path": "docs/design.md"}}})
	node, all, _ = st.TaskPlanNode(devB)
	items = UpstreamDeliverables(all, node)
	if len(items) != 1 || items[0].NodeID != "design" || items[0].Summary != "设计说明摘要" ||
		len(items[0].Artifacts) != 1 || items[0].Artifacts[0].Path != "docs/design.md" {
		t.Fatalf("上游交付摘要失真: %+v", items)
	}
	// 单条摘要截断
	_ = st.SetTaskDeliverable(design.ID, map[string]any{"run_id": "r", "summary": strings.Repeat("长", UpstreamSummaryCap+50)})
	node, all, _ = st.TaskPlanNode(devB)
	items = UpstreamDeliverables(all, node)
	if runeLen(items[0].Summary) != UpstreamSummaryCap+runeLen("…") {
		t.Fatalf("单条摘要应截断: %d", runeLen(items[0].Summary))
	}
	// 没有生效上游（第一阶段节点）与顶层任务：都不产出
	first, all, _ := st.TaskPlanNode(design)
	if first == nil || UpstreamDeliverables(all, first) != nil {
		t.Fatalf("第一阶段节点没有上游: %+v", first)
	}
	if n, a, err := st.TaskPlanNode(parent); n != nil || a != nil || err != nil {
		t.Fatalf("顶层任务不应有节点视图: %+v %v", n, err)
	}
}

func TestEngineeringDefaultProject(t *testing.T) {
	st := newEngineeringTestStore(t)
	agent, _ := st.CreateAgent(&Agent{Name: "编排者"})
	team, _ := st.CreateProject(&Project{Name: "有目录的团队", LocalDir: "D:/repos/app"})
	bare, _ := st.CreateProject(&Project{Name: "没绑目录的团队"})
	// 引用不存在的项目 → 400
	if _, err := st.CreateEngineering(&Engineering{Name: "坏引用", DefaultAgentID: agent.ID, DefaultProjectID: "nope"}); err == nil {
		t.Fatal("默认团队不存在应报错")
	}
	eng, err := st.CreateEngineering(&Engineering{Name: "默认团队工程", DefaultAgentID: agent.ID, DefaultProjectID: team.ID})
	if err != nil || eng.DefaultProjectID != team.ID {
		t.Fatalf("建工程应带上默认团队: %v %+v", err, eng)
	}
	// 列表行也带列
	list, _ := st.ListEngineerings()
	hit := false
	for _, e := range list {
		if e.ID == eng.ID && e.DefaultProjectID == team.ID {
			hit = true
		}
	}
	if !hit {
		t.Fatalf("列表行应带默认团队列: %+v", list)
	}
	// 默认团队没绑目录 → 预填不发生
	if _, err := st.UpdateEngineering(&Engineering{ID: eng.ID, Name: eng.Name, DefaultAgentID: agent.ID, DefaultProjectID: bare.ID}); err != nil {
		t.Fatal(err)
	}
	t1, err := st.CreateTask(&Task{EngineeringID: eng.ID, Title: "空目录", AssigneeID: agent.ID})
	if err != nil || t1.WorkDir != "" {
		t.Fatalf("默认团队没绑目录时不应预填: %+v %v", t1, err)
	}
	// 三个条件齐备 → 写时复制
	st.UpdateEngineering(&Engineering{ID: eng.ID, Name: eng.Name, DefaultAgentID: agent.ID, DefaultProjectID: team.ID})
	t2, _ := st.CreateTask(&Task{EngineeringID: eng.ID, Title: "预填", AssigneeID: agent.ID})
	if t2.WorkDir != "D:/repos/app" {
		t.Fatalf("应预填默认团队目录: %q", t2.WorkDir)
	}
	// 任务自带目录 → 不覆盖
	t3, _ := st.CreateTask(&Task{EngineeringID: eng.ID, Title: "自带目录", AssigneeID: agent.ID, WorkDir: "D:/mine"})
	if t3.WorkDir != "D:/mine" {
		t.Fatalf("任务自带目录不应被覆盖: %q", t3.WorkDir)
	}
	// 团队改目录不回溯已建任务
	st.UpdateProject(&Project{ID: team.ID, Name: team.Name, LocalDir: "D:/repos/other"})
	if got, _ := st.GetTask(t2.ID); got.WorkDir != "D:/repos/app" {
		t.Fatalf("写时复制不应回溯: %q", got.WorkDir)
	}
	// 删除团队 → 引用保留为悬空（无 FK），目录预填静默回落零值；原值保存不被阻断
	if err := st.DeleteProject(team.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetEngineering(eng.ID); got.DefaultProjectID != team.ID {
		t.Fatalf("删除默认团队后引用应保留（界面显示已失效）: %q", got.DefaultProjectID)
	}
	t4, _ := st.CreateTask(&Task{EngineeringID: eng.ID, Title: "团队已删", AssigneeID: agent.ID})
	if t4.WorkDir != "" {
		t.Fatalf("默认团队悬空时不应预填: %q", t4.WorkDir)
	}
	if _, err := st.UpdateEngineering(&Engineering{ID: eng.ID, Name: "改名", DefaultAgentID: agent.ID, DefaultProjectID: team.ID}); err != nil {
		t.Fatalf("悬空的原值保存不应被阻断: %v", err)
	}
	if _, err := st.UpdateEngineering(&Engineering{ID: eng.ID, Name: "改名", DefaultAgentID: agent.ID, DefaultProjectID: "nope"}); err == nil {
		t.Fatal("新指派到不存在的项目应报错")
	}
	if _, err := st.CreateEngineering(&Engineering{Name: "带悬空值新建", DefaultProjectID: team.ID}); err == nil {
		t.Fatal("新建时指向不存在的项目应报错")
	}
}

// TestPlanConcurrentWritesDoNotClobber 计划 JSON 是节点的唯一来源：调度器落实以事务内重读的库内计划
// 为准，编排器工具的写入走乐观锁——两路并发改写互不覆盖（场景方案 §9「读改写有竞态」的对策）。
func TestPlanConcurrentWritesDoNotClobber(t *testing.T) {
	st := newEngineeringTestStore(t)
	parent, _, _ := depFixture(t, st, depPlan())
	stale := savedPlan(t, st, parent.ID) // 调度器手里的副本

	// 调度器读完之后、落实之前，别处改了计划（跳过开发B）→ 落实仍成功，跳过标记不被旧副本覆盖
	if err := st.SetPlanNodeSkipped(parent.ID, "dev-b", true); err != nil {
		t.Fatal(err)
	}
	created, err := st.FulfilPlanNodes(parent.ID, stale, []PlanNodeRef{{Stage: 0, Index: 0}})
	if err != nil || len(created) != 1 {
		t.Fatalf("并发改写后落实应成功: %v %d", err, len(created))
	}
	cur := savedPlan(t, st, parent.ID)
	if cur.Stages[0].Subtasks[0].TaskID == "" || !cur.Stages[1].Subtasks[1].Skipped {
		t.Fatalf("落实回写与并发写入应并存: %+v", cur.Stages)
	}

	// 阶段被改写（节点标识变了）→ 旧副本的落实放弃，不留任务行
	rewritten := savedPlan(t, st, parent.ID)
	rewritten.Stages[1].Subtasks[0].ID = "dev-a2"
	if err := st.SetTaskPlan(parent.ID, rewritten); err != nil {
		t.Fatal(err)
	}
	if _, err := st.FulfilPlanNodes(parent.ID, cur, []PlanNodeRef{{Stage: 1, Index: 0}}); err == nil || !strings.Contains(err.Error(), "并发改写") {
		t.Fatalf("节点标识变了应放弃落实: %v", err)
	}
	children, _ := st.ListTasks(TaskFilter{ParentID: parent.ID, TopLevel: false})
	if len(children) != 1 {
		t.Fatalf("放弃落实不应留任务行: %d", len(children))
	}

	// 乐观锁写入：读到的旧值对上才写
	before, _ := st.GetTask(parent.ID)
	mine := savedPlan(t, st, parent.ID)
	mine.Stages[0].Name = "改名"
	if err := st.SetPlanNodeSkipped(parent.ID, "dev-b", false); err != nil { // 期间别处写了
		t.Fatal(err)
	}
	if ok, err := st.SetTaskPlanIfUnchanged(parent.ID, before.Plan, mine); err != nil || ok {
		t.Fatalf("旧值对不上不应写入: %v %v", ok, err)
	}
	if got := savedPlan(t, st, parent.ID); got.Stages[0].Name == "改名" || got.Stages[1].Subtasks[1].Skipped {
		t.Fatalf("并发的跳过撤销不应被覆盖: %+v", got.Stages)
	}
	fresh, _ := st.GetTask(parent.ID)
	mine = savedPlan(t, st, parent.ID)
	mine.Stages[0].Name = "改名"
	if ok, err := st.SetTaskPlanIfUnchanged(parent.ID, fresh.Plan, mine); err != nil || !ok {
		t.Fatalf("旧值对上应写入: %v %v", ok, err)
	}
	if got := savedPlan(t, st, parent.ID); got.Stages[0].Name != "改名" {
		t.Fatal("写入未生效")
	}
}

// TestRollupLaunchPendingChild 启动中的子任务（调度器刚落实、运行尚未开始）按进行中上卷——父任务离开
// 「等你」（真机冒烟实证：「仍然启动」受阻节点后父任务曾停在等你）；被用户停止后回到待开始的子任务不计。
func TestRollupLaunchPendingChild(t *testing.T) {
	st := newEngineeringTestStore(t)
	parent, _, _ := depFixture(t, st, depPlan())
	created, err := st.FulfilPlanNodes(parent.ID, savedPlan(t, st, parent.ID), []PlanNodeRef{{Stage: 0, Index: 0}})
	if err != nil || len(created) != 1 {
		t.Fatalf("落实 design: %v %d", err, len(created))
	}
	design := created[0]
	if _, _, err := st.CommitTaskTransition(parent, TaskWaiting, WaitQuestion, "子任务受阻", ActorSystem, ""); err != nil {
		t.Fatal(err)
	}
	if _, changed, err := st.RollupParentStatus(parent.ID); err != nil || !changed {
		t.Fatalf("启动中的子任务应把父任务卷回进行中: %v %v", changed, err)
	}
	if got, _ := st.GetTask(parent.ID); got.Status != TaskInProgress {
		t.Fatalf("父任务应进行中: %s", got.Status)
	}
	// 运行开始后被用户停止 → 子任务回待开始（有状态记录）：不再计入
	if _, _, err := st.ApplyTaskEvent(design.ID, TaskEvent{Kind: EvRunStarted}, ActorSystem, ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.ApplyTaskEvent(design.ID, TaskEvent{Kind: EvRunFinished, Reason: "stopped"}, ActorSystem, ""); err != nil {
		t.Fatal(err)
	}
	parent, _ = st.GetTask(parent.ID)
	if _, _, err := st.CommitTaskTransition(parent, TaskWaiting, WaitQuestion, "子任务受阻", ActorSystem, ""); err != nil {
		t.Fatal(err)
	}
	if _, changed, err := st.RollupParentStatus(parent.ID); err != nil || changed {
		t.Fatalf("被停止的子任务不应按进行中上卷: %v %v", changed, err)
	}
	if got, _ := st.GetTask(parent.ID); got.Status != TaskWaiting {
		t.Fatalf("父任务状态不应被改: %s", got.Status)
	}
}
