package store

// REQ-657-2230/M465-2230 过程视图单测（场景方案 §5.4 测试清单的存储层部分）：派生函数拆分后单 run 指标
// 不变、合并流的聚合口径、节点起止时间、合并事件的过滤与分页、体量上限、导出闸。

import (
	"testing"
	"time"
)

// 库内时间戳形态（驱动按 Go 默认格式落库）。
const dbTimeLayout = "2006-01-02 15:04:05.999999999 -0700 MST"

// evAt 一条带显式时间的事件（时间戳用库内形态）。
func evAt(conv, run, typ, data string, at time.Time) *RunEvent {
	return &RunEvent{ConversationID: conv, RunID: run, Type: typ, Data: data, CreatedAt: at.Format(dbTimeLayout)}
}

func TestParseTimePtr_Layouts(t *testing.T) {
	if _, err := parseTimePtr("2026-12-12 10:06:01.5227521 +0000 UTC"); err != nil {
		t.Fatalf("库内形态解析失败: %v", err)
	}
	if _, err := parseTimePtr("2026-12-12T10:06:01.5227521Z"); err != nil {
		t.Fatalf("RFC3339 形态解析失败: %v", err)
	}
	// 两种形态混用也能求差（存量缺陷：此前只认 RFC3339，库内时间戳全被当成 0）
	if d := msBetween("2026-12-12 10:06:01 +0000 UTC", "2026-12-12T10:06:02Z"); d != 1000 {
		t.Fatalf("混用形态求差失真: %d", d)
	}
	if _, err := parseTimePtr("不是时间"); err == nil {
		t.Fatal("垃圾时间戳应报错")
	}
}

func TestDeriveRunMetrics_SingleRunUnchanged(t *testing.T) {
	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	evs := []*RunEvent{
		evAt("c", "r1", "run.started", `{}`, t0),
		evAt("c", "r1", "subagent.enter", `{"agent":"甲"}`, t0.Add(100*time.Millisecond)),
		evAt("c", "r1", "tool.call", `{"agent":"甲","name":"read"}`, t0.Add(200*time.Millisecond)),
		evAt("c", "r1", "subagent.enter", `{"agent":"乙"}`, t0.Add(300*time.Millisecond)),
		evAt("c", "r1", "subagent.exit", `{"agent":"甲"}`, t0.Add(2100*time.Millisecond)),
		evAt("c", "r1", "run.finished", `{"elapsed_ms":5000,"usage_by_agent":[{"agent":"甲","total_tokens":700},{"agent":"乙","total_tokens":300}]}`, t0.Add(5*time.Second)),
	}
	m := DeriveRunMetrics("r1", evs)
	if m.RunID != "r1" || m.EventCount != 6 || m.ConversationID != "c" || m.Phases.ElapsedMS != 5000 {
		t.Fatalf("基础字段失真: %+v", m)
	}
	// 甲：enter→exit 2000ms；乙：未闭合，计到 run 结束（5000−300）
	if len(m.Participation) != 2 || m.Participation[0].Agent != "甲" || m.Participation[0].TotalTokens != 700 || m.Participation[0].DurationMS != 2000 {
		t.Fatalf("甲参与度失真: %+v", m.Participation)
	}
	if m.Participation[1].Agent != "乙" || m.Participation[1].TotalTokens != 300 || m.Participation[1].DurationMS != 4700 {
		t.Fatalf("乙参与度失真: %+v", m.Participation)
	}
	if DeriveRunMetrics("x", nil) != nil {
		t.Fatal("无事件应返回 nil")
	}
}

func TestDeriveRunMetrics_Merged(t *testing.T) {
	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	// 两个运行交错：运行 B 先结束，不得把运行 A 的成员在位区间提前闭合
	merged := []*RunEvent{
		evAt("a", "A", "subagent.enter", `{"agent":"甲"}`, t0.Add(100*time.Millisecond)),
		evAt("b", "B", "run.finished", `{"elapsed_ms":2000,"usage_by_agent":[{"agent":"甲","total_tokens":300}]}`, t0.Add(1*time.Second)),
		evAt("a", "A", "subagent.exit", `{"agent":"甲"}`, t0.Add(3100*time.Millisecond)),
		evAt("a", "A", "run.finished", `{"elapsed_ms":5000,"usage_by_agent":[{"agent":"甲","total_tokens":700}]}`, t0.Add(5*time.Second)),
	}
	m := DeriveRunMetrics("", merged)
	if m.RunID != "" || m.EventCount != 4 {
		t.Fatalf("基础字段失真: %+v", m)
	}
	if len(m.Participation) != 1 || m.Participation[0].Agent != "甲" || m.Participation[0].TotalTokens != 1000 {
		t.Fatalf("token 应跨运行累加: %+v", m.Participation)
	}
	if m.Participation[0].DurationMS != 3000 {
		t.Fatalf("在位区间应只在所属运行处闭合（期望 3000）: %d", m.Participation[0].DurationMS)
	}
	if m.Phases.ElapsedMS != 7000 {
		t.Fatalf("耗时应按运行相加（期望 7000）: %d", m.Phases.ElapsedMS)
	}
	// 同名工作流节点跨运行配对不串、合并视图归并为一条
	wf := []*RunEvent{
		evAt("a", "A", "workflow.node", `{"node":"调研","phase":"started"}`, t0),
		evAt("b", "B", "workflow.node", `{"node":"调研","phase":"started"}`, t0.Add(10*time.Millisecond)),
		evAt("a", "A", "workflow.node", `{"node":"调研","phase":"completed"}`, t0.Add(1500*time.Millisecond)),
		evAt("b", "B", "workflow.node", `{"node":"调研","phase":"completed"}`, t0.Add(1700*time.Millisecond)),
	}
	w := DeriveRunMetrics("", wf)
	if len(w.Phases.WorkflowNodes) != 1 || w.Phases.WorkflowNodes[0].DurationMS != 3190 || w.Phases.WorkflowNodes[0].Open {
		t.Fatalf("合并视图工作流节点归并失真: %+v", w.Phases.WorkflowNodes)
	}
	// 未闭合的工作流节点如实标注（单 run 视图一条）
	w2 := DeriveRunMetrics("A", wf[:1])
	if len(w2.Phases.WorkflowNodes) != 1 || !w2.Phases.WorkflowNodes[0].Open {
		t.Fatalf("未闭合节点应标注 Open: %+v", w2.Phases.WorkflowNodes)
	}
}

func TestTimingFromLogs(t *testing.T) {
	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	at := func(ms int) string { return t0.Add(time.Duration(ms) * time.Millisecond).Format(time.RFC3339Nano) }
	logs := []*TaskStatusLog{
		{ToStatus: TaskInProgress, CreatedAt: at(0)},
		{ToStatus: TaskWaiting, CreatedAt: at(1000)}, // 进行 1000ms 后挂起
		{ToStatus: TaskInProgress, CreatedAt: at(5000)},
		{ToStatus: TaskDone, CreatedAt: at(6500)}, // 再进行 1500ms
	}
	started, ended, active := timingFromLogs(logs, at(99999))
	if started != at(0) || ended != at(6500) || active != 2500 {
		t.Fatalf("起止/累计失真: %s %s %d", started, ended, active)
	}
	// 仍在进行中：未闭合区间计到查询时刻，ended 为空
	if s, e, a := timingFromLogs([]*TaskStatusLog{{ToStatus: TaskInProgress, CreatedAt: at(0)}}, at(4000)); s != at(0) || e != "" || a != 4000 {
		t.Fatalf("进行中口径失真: %s %q %d", s, e, a)
	}
	// 没有进行过就被取消：started 取最早一条记录
	if s, e, a := timingFromLogs([]*TaskStatusLog{{ToStatus: TaskCancelled, CreatedAt: at(0)}}, at(0)); s != at(0) || e != at(0) || a != 0 {
		t.Fatalf("只取消口径失真: %s %q %d", s, e, a)
	}
	if s, e, a := timingFromLogs(nil, at(0)); s != "" || e != "" || a != 0 {
		t.Fatalf("无记录应为空: %s %q %d", s, e, a)
	}
}

func TestProcessExportable(t *testing.T) {
	node := func(state string, taskID string) ProcessNode { return ProcessNode{State: state, TaskID: taskID} }
	cases := []struct {
		name   string
		parent *Task
		nodes  []ProcessNode
		ok     bool
	}{
		{"已完成", &Task{Status: TaskDone}, []ProcessNode{node(NodeProgress, "t1")}, true},
		{"等你整体确认", &Task{Status: TaskWaiting, WaitingKind: WaitDeliverable}, []ProcessNode{node(NodeDone, "t1")}, true},
		{"等你回答但节点全部终态", &Task{Status: TaskWaiting, WaitingKind: WaitQuestion}, []ProcessNode{node(NodeDone, "t1")}, true},
		{"节点全部终态", &Task{Status: TaskInProgress}, []ProcessNode{node(NodeDone, "t1"), node(NodeCancelled, "t2"), node(NodeSkipped, "t3")}, true},
		{"有节点未了结", &Task{Status: TaskInProgress}, []ProcessNode{node(NodeDone, "t1"), node(NodeWaiting, "t2")}, false},
		{"未落实节点不算终态", &Task{Status: TaskInProgress}, []ProcessNode{node(NodePending, ""), node(NodeDone, "t1")}, false},
		{"受阻节点不算终态", &Task{Status: TaskInProgress}, []ProcessNode{node(NodeBlocked, "")}, false},
		{"没有节点", &Task{Status: TaskInProgress}, nil, false},
	}
	for _, c := range cases {
		ok, why := processExportable(c.parent, c.nodes)
		if ok != c.ok || (ok != (why == "")) {
			t.Fatalf("%s: 期望 %v 得 %v（%q）", c.name, c.ok, ok, why)
		}
	}
}

// processFixture 四节点计划全部落实、各有绑定会话，并按固定时间戳落了事件：
// 父任务（编排器）一个运行；设计一个运行完成；开发A 一个运行经审批完成；开发B 被停止后取消；验收未启动。
type processFixture struct {
	st     *Store
	parent *Task
	tasks  map[string]*Task // 节点 id → 任务行
	conv   map[string]string
}

func newProcessFixture(t *testing.T) *processFixture {
	t.Helper()
	st := newMetricsTestStore(t)
	agent, err := st.CreateAgent(&Agent{Name: "编排者"})
	if err != nil {
		t.Fatal(err)
	}
	eng, err := st.CreateEngineering(&Engineering{Name: "过程工程", DefaultAgentID: agent.ID})
	if err != nil {
		t.Fatal(err)
	}
	parent, err := st.CreateTask(&Task{EngineeringID: eng.ID, Title: "交付", AssigneeID: agent.ID})
	if err != nil {
		t.Fatal(err)
	}
	sub := func(id, title string, deps ...string) StageSubtask {
		return StageSubtask{ID: id, Title: title, Goal: "产出 " + title, Acceptance: []string{"有产出"}, DependsOn: deps}
	}
	plan := &StagePlan{Complexity: "high", Split: true, Stages: []StageGate{
		{Name: "设计", Gate: GateConfirm, Subtasks: []StageSubtask{sub("design", "设计说明")}},
		{Name: "开发", Gate: GateConfirm, Subtasks: []StageSubtask{sub("dev-a", "开发A", "design"), sub("dev-b", "开发B", "design")}},
		{Name: "验收", Gate: GateAuto, Subtasks: []StageSubtask{sub("verify", "验收", "dev-a", "dev-b")}},
	}}
	if err := st.SetTaskPlan(parent.ID, plan); err != nil {
		t.Fatal(err)
	}
	var refs []PlanNodeRef
	for i := range plan.Stages {
		for j := range plan.Stages[i].Subtasks {
			refs = append(refs, PlanNodeRef{Stage: i, Index: j})
		}
	}
	rows, err := st.FulfilPlanNodes(parent.ID, plan, refs)
	if err != nil {
		t.Fatal(err)
	}
	f := &processFixture{st: st, parent: parent, tasks: map[string]*Task{}, conv: map[string]string{}}
	bind := func(key string, tk *Task) {
		aid := agent.ID
		conv, err := st.CreateConversation(&Conversation{AgentID: &aid, Title: "会话-" + key, Scope: "agent"})
		if err != nil {
			t.Fatal(err)
		}
		if _, bound, err := st.BindTaskConversation(tk.ID, conv.ID); err != nil || !bound {
			t.Fatalf("绑定会话失败 %s: %v %v", key, err, bound)
		}
		f.conv[key] = conv.ID
	}
	bind("p", parent)
	for i, id := range []string{"design", "dev-a", "dev-b", "verify"} {
		f.tasks[id] = rows[i]
		bind(id, rows[i])
	}
	// 状态流转（任务 id 顺序：设计完成；开发A 经审批完成；开发B 停止后取消；验收未动）
	d, a, b := f.tasks["design"], f.tasks["dev-a"], f.tasks["dev-b"]
	step := func(tk *Task, ev TaskEvent) {
		if _, _, err := st.ApplyTaskEvent(tk.ID, ev, ActorSystem, ""); err != nil {
			t.Fatal(err)
		}
	}
	step(d, TaskEvent{Kind: EvStart})
	step(d, TaskEvent{Kind: EvRunFinished, Reason: RunCompleted})
	step(d, TaskEvent{Kind: EvUserConfirm})
	step(a, TaskEvent{Kind: EvStart})
	step(a, TaskEvent{Kind: EvSuspended, Wait: WaitApproval})
	step(a, TaskEvent{Kind: EvRunStarted})
	step(a, TaskEvent{Kind: EvRunFinished, Reason: RunCompleted})
	step(a, TaskEvent{Kind: EvUserConfirm})
	step(b, TaskEvent{Kind: EvStart})
	step(b, TaskEvent{Kind: EvRunFinished, Reason: RunStopped})
	step(b, TaskEvent{Kind: EvUserCancel})
	// 事件（毫秒偏移确定，时间正序；schema_version 盖 2）
	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	ins := func(key, run, typ, data string, ms int) {
		at := t0.Add(time.Duration(ms) * time.Millisecond)
		if _, err := st.DB.Exec(`INSERT INTO run_event (id,conversation_id,run_id,type,data,created_at,schema_version) VALUES (?,?,?,?,?,?,?)`,
			NewID(), f.conv[key], run, typ, data, at.Format(dbTimeLayout), 2); err != nil {
			t.Fatal(err)
		}
	}
	ins("p", "p1", "run.started", `{}`, 0)
	ins("p", "p1", "model.step", `{}`, 1)
	ins("p", "p1", "message.delta", `{"delta":"好"}`, 2)
	ins("p", "p1", "tool.call", `{"name":"plan_propose"}`, 3)
	ins("p", "p1", "run.finished", `{"reason":"completed","usage":{"total_tokens":100}}`, 4)
	ins("design", "d1", "run.started", `{}`, 10)
	ins("design", "d1", "tool.call", `{"agent":"甲","name":"read_file"}`, 11)
	ins("design", "d1", "tool.call", `{"agent":"甲","name":"grep"}`, 12)
	ins("design", "d1", "run.finished", `{"reason":"completed","elapsed_ms":4000,"usage_by_agent":[{"agent":"甲","total_tokens":700}]}`, 13)
	ins("dev-a", "a1", "run.started", `{"task_upstream":[{"node_id":"design"}]}`, 20)
	ins("dev-a", "a1", "tool.call", `{"agent":"乙","name":"write_file"}`, 21)
	ins("dev-a", "a1", "approval.request", `{"tool_name":"run_command"}`, 22)
	ins("dev-a", "a1", "approval.granted", `{}`, 23)
	ins("dev-a", "a1", "run.finished", `{"reason":"completed","elapsed_ms":2500,"usage":{"total_tokens":300}}`, 24)
	ins("dev-b", "b1", "run.started", `{}`, 30)
	ins("dev-b", "b1", "run.finished", `{"reason":"stopped"}`, 31)
	return f
}

func TestTaskProcess_NodesMetricsAndExportGate(t *testing.T) {
	f := newProcessFixture(t)
	p, err := f.st.TaskProcess(f.parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Stages) != 3 || p.Stages[2].Name != "验收" || p.Stages[2].Gate != GateAuto {
		t.Fatalf("阶段行失真: %+v", p.Stages)
	}
	byID := map[string]ProcessNode{}
	for _, n := range p.Nodes {
		byID[n.ID] = n
	}
	if len(p.Nodes) != 4 {
		t.Fatalf("节点数失真: %d", len(p.Nodes))
	}
	des, devA, devB, ver := byID["design"], byID["dev-a"], byID["dev-b"], byID["verify"]
	if des.State != TaskDone || devA.State != TaskDone || devB.State != TaskCancelled || ver.State != TaskTodo {
		t.Fatalf("节点状态失真: %s %s %s %s", des.State, devA.State, devB.State, ver.State)
	}
	if des.TaskID != f.tasks["design"].ID || des.AssigneeType != AssigneeAgent || des.AssigneeID != f.parent.AssigneeID {
		t.Fatalf("设计节点的任务行/负责人失真: %+v", des)
	}
	if des.StageNo != 1 || devA.StageNo != 2 || ver.DependsOn[0] != "dev-a" || ver.DependsOn[1] != "dev-b" {
		t.Fatalf("阶段号/依赖失真: %+v %+v", des, ver)
	}
	// 起止时间取自状态记录：设计起了也了结；验收没有记录
	if des.StartedAt == "" || des.EndedAt == "" {
		t.Fatalf("设计节点应有起止时间: %+v", des)
	}
	if ver.StartedAt != "" || ver.EndedAt != "" || ver.ActiveMS != 0 {
		t.Fatalf("未启动的节点不应有起止时间: %+v", ver)
	}
	// 运行情况
	if des.RunCount != 1 || des.EventCount != 4 || des.TotalTokens != 700 {
		t.Fatalf("设计节点运行情况失真: %+v", des)
	}
	if devA.RunCount != 1 || devA.EventCount != 5 || devA.TotalTokens != 300 {
		t.Fatalf("开发A 运行情况失真: %+v", devA)
	}
	if ver.RunCount != 0 || ver.EventCount != 0 {
		t.Fatalf("没有事件的会话应为零: %+v", ver)
	}
	// 编排器（父任务自身的会话）
	if p.Orchestrator == nil || p.Orchestrator.ID != ProcessOrchestratorNode || p.Orchestrator.RunCount != 1 || p.Orchestrator.EventCount != 5 || p.Orchestrator.TotalTokens != 100 {
		t.Fatalf("编排器行失真: %+v", p.Orchestrator)
	}
	// 聚合指标
	m := p.Metrics
	if m == nil || m.RunID != "" || m.RunCount != 4 || m.EventCount != 10 {
		t.Fatalf("聚合指标基础字段失真: %+v", m)
	}
	if len(m.Participation) != 2 || m.Participation[0].Agent != "甲" || m.Participation[0].TotalTokens != 700 || m.Participation[0].ToolCalls != 2 {
		t.Fatalf("参与度累加失真: %+v", m.Participation)
	}
	if m.Participation[1].Agent != "乙" || m.Participation[1].ToolCalls != 1 {
		t.Fatalf("乙参与度失真: %+v", m.Participation)
	}
	if m.Interventions.ApprovalRequests != 1 || m.Interventions.ApprovalGranted != 1 {
		t.Fatalf("介入计数累加失真: %+v", m.Interventions)
	}
	if m.Phases.ElapsedMS != 6500 || m.SpanMS != 31 || m.StartedAt == "" || m.EndedAt == "" {
		t.Fatalf("耗时/跨度失真: elapsed=%d span=%d %s~%s", m.Phases.ElapsedMS, m.SpanMS, m.StartedAt, m.EndedAt)
	}
	// 逐节点耗时：只列启动过的节点（设计、开发A、开发B），编排器单列不在其中
	if len(m.NodeSpans) != 3 || m.NodeSpans[0].Name != "设计说明" || m.NodeSpans[2].Open {
		t.Fatalf("逐节点耗时失真: %+v", m.NodeSpans)
	}
	if p.EventCount != 16 || p.KeyEventCount != 14 {
		t.Fatalf("事件计数失真: %d %d", p.EventCount, p.KeyEventCount)
	}
	// 导出闸：验收未启动——不可导出并给原因
	if p.Exportable || p.ExportBlocked == "" {
		t.Fatalf("未了结不应可导出: %+v", p.Exportable)
	}
	// 验收取消后已落实节点全部终态——可导出
	if _, _, err := f.st.ApplyTaskEvent(f.tasks["verify"].ID, TaskEvent{Kind: EvUserCancel}, ActorUser, ""); err != nil {
		t.Fatal(err)
	}
	p2, err := f.st.TaskProcess(f.parent.ID)
	if err != nil || !p2.Exportable || p2.ExportBlocked != "" {
		t.Fatalf("全部终态应可导出: %+v %v", p2, err)
	}
}

func TestListProcessEvents(t *testing.T) {
	f := newProcessFixture(t)
	pid := f.parent.ID
	// 默认只取关键类型：流式增量与调试细节不在内
	page, err := f.st.ListProcessEvents(pid, ProcessEventQuery{})
	if err != nil || page.Total != 14 || len(page.Items) != 14 || page.Limit != ProcessEventDefaultLimit {
		t.Fatalf("默认页失真: %+v %v", page, err)
	}
	seen := map[string]int{}
	for _, e := range page.Items {
		seen[e.Type]++
	}
	if seen["model.step"] != 0 || seen["message.delta"] != 0 || seen["run.started"] != 4 || seen["tool.call"] != 4 {
		t.Fatalf("关键类型集失真: %v", seen)
	}
	// 时间正序＋所属节点标注
	first, last := page.Items[0], page.Items[len(page.Items)-1]
	if first.Type != "run.started" || first.NodeID != ProcessOrchestratorNode || first.NodeTitle != ProcessOrchestratorTitle || first.TaskID != pid {
		t.Fatalf("首条应为编排器的运行开始: %+v", first)
	}
	if last.Type != "run.finished" || last.NodeID != "dev-b" || last.NodeTitle != "开发B" || last.TaskID != f.tasks["dev-b"].ID {
		t.Fatalf("末条应为开发B 的运行结束: %+v", last)
	}
	// 事件字段原样（可直接喂离线回放）
	if first.ID == "" || first.ConversationID != f.conv["p"] || first.RunID != "p1" || first.SchemaVersion != 2 || first.CreatedAt == "" {
		t.Fatalf("事件字段失真: %+v", first)
	}
	// 全量
	if all, err := f.st.ListProcessEvents(pid, ProcessEventQuery{All: true}); err != nil || all.Total != 16 {
		t.Fatalf("全量失真: %d %v", all.Total, err)
	}
	// 类型前缀
	if r, err := f.st.ListProcessEvents(pid, ProcessEventQuery{Types: []string{"run."}}); err != nil || r.Total != 8 {
		t.Fatalf("前缀 run. 失真: %d %v", r.Total, err)
	}
	if r, err := f.st.ListProcessEvents(pid, ProcessEventQuery{Types: []string{"model.step", "message."}}); err != nil || r.Total != 2 {
		t.Fatalf("前缀 model.step/message. 失真: %d %v", r.Total, err)
	}
	// 按节点
	if r, err := f.st.ListProcessEvents(pid, ProcessEventQuery{NodeID: "design"}); err != nil || r.Total != 4 {
		t.Fatalf("节点过滤失真: %d %v", r.Total, err)
	} else {
		for _, e := range r.Items {
			if e.TaskID != f.tasks["design"].ID || e.NodeID != "design" {
				t.Fatalf("节点过滤混入他节点事件: %+v", e)
			}
		}
	}
	if r, err := f.st.ListProcessEvents(pid, ProcessEventQuery{NodeID: ProcessOrchestratorNode}); err != nil || r.Total != 3 {
		t.Fatalf("编排器过滤失真: %d %v", r.Total, err)
	}
	for _, id := range []string{"verify", "nope"} {
		if r, err := f.st.ListProcessEvents(pid, ProcessEventQuery{NodeID: id}); err != nil || r.Total != 0 || len(r.Items) != 0 {
			t.Fatalf("无事件节点 %s 应为空页: %+v %v", id, r, err)
		}
	}
	// 分页与单页上限
	if r, err := f.st.ListProcessEvents(pid, ProcessEventQuery{Limit: 5}); err != nil || len(r.Items) != 5 || r.Total != 14 {
		t.Fatalf("分页失真: %d %d %v", len(r.Items), r.Total, err)
	}
	if r, err := f.st.ListProcessEvents(pid, ProcessEventQuery{Offset: 13}); err != nil || len(r.Items) != 1 {
		t.Fatalf("末页失真: %d %v", len(r.Items), err)
	}
	if r, err := f.st.ListProcessEvents(pid, ProcessEventQuery{Offset: 14}); err != nil || len(r.Items) != 0 || r.Total != 14 {
		t.Fatalf("越界页应为空: %+v %v", r, err)
	}
	if r, err := f.st.ListProcessEvents(pid, ProcessEventQuery{Limit: 5000}); err != nil || r.Limit != ProcessEventMaxLimit {
		t.Fatalf("单页上限未生效: %d %v", r.Limit, err)
	}
	// 未知任务
	if _, err := f.st.ListProcessEvents("nope", ProcessEventQuery{}); err != ErrNotFound {
		t.Fatalf("未知任务应 ErrNotFound: %v", err)
	}
}

func TestListProcessEventsAll_Export(t *testing.T) {
	f := newProcessFixture(t)
	evs, err := f.st.ListProcessEventsAll(f.parent.ID)
	if err != nil || len(evs) != 16 {
		t.Fatalf("全量导出失真: %d %v", len(evs), err)
	}
	// REQ-671 迭代：导出无上限——超过原 20000 上限也不再拒绝，整任务一起导出不静默截断
	tx, err := f.st.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 12, 11, 0, 0, 0, time.UTC)
	const extra = 20001
	for i := 0; i < extra; i++ {
		if _, err := tx.Exec(`INSERT INTO run_event (id,conversation_id,run_id,type,data,created_at,schema_version) VALUES (?,?,?,?,?,?,?)`,
			NewID(), f.conv["p"], "px", "message.delta", "{}", t0.Add(time.Duration(i)*time.Millisecond).Format(dbTimeLayout), 2); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	evs2, err := f.st.ListProcessEventsAll(f.parent.ID)
	if err != nil {
		t.Fatalf("超原上限不应报错: %v", err)
	}
	if len(evs2) != 16+extra {
		t.Fatalf("全量导出应含全部事件: %d", len(evs2))
	}
	// 空任务（没有任何绑定会话）导出为空集而不是报错
	eng, err := f.st.GetEngineering(f.parent.EngineeringID)
	if err != nil {
		t.Fatal(err)
	}
	lone, err := f.st.CreateTask(&Task{EngineeringID: eng.ID, Title: "光杆", AssigneeID: f.parent.AssigneeID})
	if err != nil {
		t.Fatal(err)
	}
	if evs, err := f.st.ListProcessEventsAll(lone.ID); err != nil || len(evs) != 0 {
		t.Fatalf("无会话任务应导出空集: %d %v", len(evs), err)
	}
	if p, err := f.st.TaskProcess(lone.ID); err != nil || p.Metrics != nil || p.Orchestrator != nil || len(p.Nodes) != 0 || p.Exportable {
		t.Fatalf("无会话任务的过程视图应为空: %+v %v", p, err)
	}
}
