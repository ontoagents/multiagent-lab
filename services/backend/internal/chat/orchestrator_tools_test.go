package chat

// REQ-642-c3b2/M450-c3b2 编排器工具单测：plan_propose 落计划＋父任务转等裁决；subtask_create 只写
// 第一个尚无子任务的阶段（越界/重复阶段退回）＋推进回调；deliverable_read 读交付摘要。
// REQ-654-e9bf/M462-e9bf：两个工具收节点 id／依赖／负责人（校验与回喂）。
// REQ-655-8c1b/M463-8c1b：子任务简报注入上游交付摘要。
// REQ-656-0daf/M464-0daf：可指派成员清单进简报（不含内置智能体；默认团队及其成员置顶）。

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	einotool "github.com/cloudwego/eino/components/tool"

	"github.com/ontoagents/ontoagents/backend/internal/store"
)

func orchFixture(t *testing.T) (*store.Store, *store.Task) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "orch.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	agent, _ := st.CreateAgent(&store.Agent{Name: "编排者"})
	eng, _ := st.CreateEngineering(&store.Engineering{Name: "分层工程", DefaultAgentID: agent.ID})
	parent, err := st.CreateTask(&store.Task{EngineeringID: eng.ID, Title: "父任务", AssigneeID: agent.ID})
	if err != nil {
		t.Fatal(err)
	}
	return st, parent
}

func savedPlanOf(st *store.Store, taskID string) *store.StagePlan {
	p, err := st.GetTask(taskID)
	if err != nil {
		return nil
	}
	plan, _ := store.ParseStagePlan(p.Plan)
	return plan
}

func invokeTool(t *testing.T, tl einotool.BaseTool, args string) string {
	t.Helper()
	inv, ok := tl.(interface {
		InvokableRun(ctx context.Context, argumentsInJSON string, opts ...einotool.Option) (string, error)
	})
	if !ok {
		t.Fatal("工具未实现 InvokableRun")
	}
	out, err := inv.InvokableRun(context.Background(), args)
	if err != nil {
		t.Fatalf("工具调用失败: %v", err)
	}
	return out
}

func toolByName(t *testing.T, tools []einotool.BaseTool, name string) einotool.BaseTool {
	t.Helper()
	ctx := context.Background()
	for _, tl := range tools {
		if ti, err := tl.Info(ctx); err == nil && ti != nil && ti.Name == name {
			return tl
		}
	}
	t.Fatalf("缺工具 %s", name)
	return nil
}

func TestOrchestratorTools(t *testing.T) {
	st, parent := orchFixture(t)
	advanced := 0
	tools := orchestratorTools(OrchestratorToolDeps{Store: st, TaskID: parent.ID,
		OnPlanNodesAdded: func(string) { advanced++ }})

	// plan_propose：落计划＋父任务转等你·裁决
	out := invokeTool(t, toolByName(t, tools, "plan_propose"), `{"complexity":"high","split":true,"stages":[
		{"name":"分析","gate":"confirm","subtasks":[{"title":"a","goal":"ga","acceptance":["ac"]}]},
		{"name":"验收","gate":"auto","subtasks":[{"title":"b","goal":"gb","acceptance":["ac"]}]}]}`)
	if strings.Contains(out, "error") {
		t.Fatalf("合法计划不应报错: %s", out)
	}
	if !strings.Contains(out, "路线图已提交") {
		t.Fatalf("回执失真: %s", out)
	}
	if got, _ := st.GetTask(parent.ID); got.Status != store.TaskWaiting || got.WaitingKind != store.WaitDecision {
		t.Fatalf("提交计划后父任务应等你·裁决: %s/%s", got.Status, got.WaitingKind)
	}
	// 落库的计划带缺省节点标识
	if saved := savedPlanOf(st, parent.ID); saved == nil || saved.Stages[0].Subtasks[0].ID != "s1n1" || saved.Stages[1].Subtasks[0].ID != "s2n1" {
		t.Fatalf("节点应带缺省标识: %+v", saved)
	}
	// plan_propose 不合规 → 人话错误退回
	out = invokeTool(t, toolByName(t, tools, "plan_propose"), `{"complexity":"high","split":true,"stages":[
		{"name":"坏","gate":"never","subtasks":[{"title":"a","goal":"ga","acceptance":["ac"]}]}]}`)
	if !strings.Contains(out, "非法") {
		t.Fatalf("非法 gate 应退回: %s", out)
	}
	// 负责人不存在 → 人话退回，计划不落
	out = invokeTool(t, toolByName(t, tools, "plan_propose"), `{"complexity":"high","split":true,"stages":[
		{"name":"指派","gate":"confirm","subtasks":[{"title":"a","goal":"ga","acceptance":["ac"],"assignee_id":"ghost"}]}]}`)
	if !strings.Contains(out, "负责人不存在") {
		t.Fatalf("负责人不存在应退回: %s", out)
	}
	if cur := savedPlanOf(st, parent.ID); len(cur.Stages) != 2 {
		t.Fatalf("不合规的计划不应覆盖已落库计划: %+v", cur.Stages)
	}
	// 依赖成环 → 退回
	out = invokeTool(t, toolByName(t, tools, "plan_propose"), `{"complexity":"high","split":true,"stages":[
		{"name":"一","gate":"confirm","subtasks":[{"id":"x","title":"x","goal":"g","acceptance":["a"],"depends_on":["y"]},
		 {"id":"y","title":"y","goal":"g","acceptance":["a"],"depends_on":["x"]}]}]}`)
	if !strings.Contains(out, "成环") {
		t.Fatalf("成环依赖应退回: %s", out)
	}

	// subtask_create：两阶段都已有子任务 → 无前沿阶段可写
	out = invokeTool(t, toolByName(t, tools, "subtask_create"), `{"stage_no":1,"subtasks":[{"title":"再来","goal":"g","acceptance":["a"]}]}`)
	if !strings.Contains(out, "不可改") {
		t.Fatalf("已有子任务的阶段应不可改: %s", out)
	}
	// 换一份只填了第一阶段的计划：前沿=阶段 2；跳段/重复写阶段 1 都退回
	invokeTool(t, toolByName(t, tools, "plan_propose"), `{"complexity":"high","split":true,"stages":[
		{"name":"分析","gate":"confirm","subtasks":[{"id":"a","title":"a","goal":"ga","acceptance":["ac"]}]},
		{"name":"验收","gate":"auto","subtasks":[]}]}`)
	out = invokeTool(t, toolByName(t, tools, "subtask_create"), `{"stage_no":1,"subtasks":[{"title":"再来","goal":"g","acceptance":["a"]}]}`)
	if !strings.Contains(out, "只能写入第一个尚无子任务的阶段") {
		t.Fatalf("已有子任务的阶段应退回: %s", out)
	}
	// 依赖不存在的节点 → 退回
	out = invokeTool(t, toolByName(t, tools, "subtask_create"), `{"stage_no":2,"subtasks":[{"id":"b","title":"b","goal":"g","acceptance":["a"],"depends_on":["nope"]}]}`)
	if !strings.Contains(out, "不存在") {
		t.Fatalf("悬空依赖应退回: %s", out)
	}
	// 写入阶段 2：依赖阶段 1 的 a、指派团队——节点进计划、推进回调触发；任务行由调度器落实（本测试不接线）
	team, err := st.CreateProject(&store.Project{Name: "研发团队"})
	if err != nil {
		t.Fatal(err)
	}
	out = invokeTool(t, toolByName(t, tools, "subtask_create"), `{"stage_no":2,"subtasks":[
		{"id":"b","title":"b","goal":"gb","acceptance":["ac"],"depends_on":["a"],"assignee_type":"project","assignee_id":"`+team.ID+`"}]}`)
	if !strings.Contains(out, "已把阶段 2") {
		t.Fatalf("写入回执失真: %s", out)
	}
	if advanced != 1 {
		t.Fatalf("写入计划后应触发推进回调 1 次: %d", advanced)
	}
	saved := savedPlanOf(st, parent.ID)
	if len(saved.Stages[1].Subtasks) != 1 || saved.Stages[1].Subtasks[0].ID != "b" ||
		len(saved.Stages[1].Subtasks[0].DependsOn) != 1 || saved.Stages[1].Subtasks[0].AssigneeType != store.AssigneeProject {
		t.Fatalf("阶段 2 节点应带依赖与负责人写入计划: %+v", saved.Stages[1].Subtasks)
	}
	if subs, _ := st.StageSubtasks(parent.ID, 2); len(subs) != 0 {
		t.Fatalf("工具只写计划不建任务行: %+v", subs)
	}

	// deliverable_read：子任务落交付卡后读摘要；无交付卡报错（手工建一行子任务承载交付卡）
	parentTask, _ := st.GetTask(parent.ID)
	sub, err := st.CreateSubtask(parentTask, 1, store.StageSubtask{Title: "a", Goal: "ga", Acceptance: []string{"ac"}})
	if err != nil {
		t.Fatal(err)
	}
	_ = st.SetTaskDeliverable(sub.ID, map[string]any{"run_id": "r1", "summary": "子任务完成",
		"artifacts": []map[string]any{{"name": "out.md", "path": "D:/w/out.md"}}, "unfinished": []string{}, "unverified": []string{}})
	out = invokeTool(t, toolByName(t, tools, "deliverable_read"), `{"subtask_id":"`+sub.ID+`"}`)
	if !strings.Contains(out, "子任务完成") || !strings.Contains(out, "out.md") {
		t.Fatalf("交付读取失真: %s", out)
	}
	out = invokeTool(t, toolByName(t, tools, "deliverable_read"), `{"subtask_id":"nope"}`)
	if !strings.Contains(out, "error") {
		t.Fatalf("不存在的子任务应报错: %s", out)
	}

	// subtask_list：列全部节点（含未落实的）——节点 id、阶段号、状态、依赖
	out = invokeTool(t, toolByName(t, tools, "subtask_list"), `{}`)
	for _, want := range []string{`"node_id":"a"`, `"stage_no":1`, `"node_id":"b"`, `"depends_on":["a"]`, `"state":"pending"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("清单缺 %s: %s", want, out)
		}
	}
}

// TestOrchestratorBriefings 编排简报：可指派成员清单（非内置智能体＋项目；默认团队及其成员置顶；
// 上限截断）与按节点状态的进度。
func TestOrchestratorBriefings(t *testing.T) {
	st, parent := orchFixture(t)
	asm := &Assembler{Store: st}
	orch, _ := st.GetTask(parent.ID)
	eng, _ := st.GetEngineering(parent.EngineeringID)
	if _, err := st.CreateAgent(&store.Agent{Name: "开发角色", Description: "写代码"}); err != nil {
		t.Fatal(err)
	}
	devs, _ := st.ListAgents()
	var dev *store.Agent
	for _, a := range devs {
		if a.Name == "开发角色" {
			dev = a
		}
	}
	team, err := st.CreateProject(&store.Project{Name: "研发团队", Description: "交付软件"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetProjectAgents(team.ID, []store.ProjectMember{{AgentID: dev.ID, Role: "member"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateProject(&store.Project{Name: "备用协作"}); err != nil { // 名称排序本应排最前
		t.Fatal(err)
	}
	// 内置智能体（迁移 seed 的平台助手等）不进可指派清单
	builtinName := ""
	for _, a := range devs {
		if a.IsBuiltin {
			builtinName = a.Name
		}
	}

	// 首跑简报：出计划的写法（id/依赖/分派）＋成员清单
	first := orchestratorProtocolBriefing(orch, asm.planRosterSection(eng.ID))
	for _, want := range []string{"depends_on", "assignee_id", "可指派成员", "开发角色（id=", "：写代码", "团队《研发团队》", "成员：开发角色"} {
		if !strings.Contains(first, want) {
			t.Fatalf("首跑简报缺 %q:\n%s", want, first)
		}
	}
	if builtinName != "" && strings.Contains(first, builtinName+"（id=") {
		t.Fatalf("内置智能体 %s 不应进可指派清单:\n%s", builtinName, first)
	}
	// 未设默认团队：按名称排序（「备用协作」排最前）
	plain := strings.Join(strings.Fields(asm.planRosterSection(eng.ID)), " ")
	if !(strings.Index(plain, "备用协作") < strings.Index(plain, "研发团队")) {
		t.Fatalf("未设默认团队时应按名称排序: %s", plain)
	}
	// 设了默认团队：该团队与其成员排在其余成员之前
	if _, err := st.UpdateEngineering(&store.Engineering{ID: eng.ID, Name: eng.Name, DefaultAgentID: orch.AssigneeID, DefaultProjectID: team.ID}); err != nil {
		t.Fatal(err)
	}
	plain = strings.Join(strings.Fields(asm.planRosterSection(eng.ID)), " ")
	// 团队本身排第一、成员紧随（成员名称序在团队之前也不抢先——真机冒烟实证），其余成员靠后
	if teamAt, devAt, otherAt := strings.Index(plain, "研发团队"), strings.Index(plain, "开发角色（id="), strings.Index(plain, "备用协作"); !(teamAt < devAt && devAt < otherAt) {
		t.Fatalf("默认团队应排最前、成员紧随、其余成员靠后: %s", plain)
	}

	// 进度简报：按节点状态列进度并带节点 id
	plan := &store.StagePlan{Split: true, Stages: []store.StageGate{
		{Name: "设计", Gate: store.GateConfirm, Subtasks: []store.StageSubtask{
			{ID: "design", Title: "设计说明", Goal: "g", Acceptance: []string{"x"}},
			{ID: "build", Title: "实现", Goal: "g", Acceptance: []string{"x"}, DependsOn: []string{"design"}},
		}},
		{Name: "验收", Gate: store.GateAuto},
	}}
	if err := st.SetTaskPlan(parent.ID, plan); err != nil {
		t.Fatal(err)
	}
	orch, _ = st.GetTask(parent.ID)
	wake := orchestratorBriefing(orch, plan, asm.planNodesOf(orch), asm.planRosterSection(eng.ID))
	for _, want := range []string{"design [就绪待启动] 设计说明", "build [未启动] 实现，依赖 design", "验收（门=auto）：还没有子任务", "可指派成员"} {
		if !strings.Contains(wake, want) {
			t.Fatalf("进度简报缺 %q:\n%s", want, wake)
		}
	}

	// 清单上限：超出截断并注明
	for i := 0; i < planRosterCap; i++ {
		if _, err := st.CreateAgent(&store.Agent{Name: strings.Repeat("色", i+1)}); err != nil {
			t.Fatal(err)
		}
	}
	roster := asm.planRosterSection(eng.ID)
	if strings.Count(roster, "（id=") != planRosterCap || !strings.Contains(roster, "未列出") {
		t.Fatalf("清单应截断到 %d 条并注明: %d", planRosterCap, strings.Count(roster, "（id="))
	}
	if (&Assembler{}).planRosterSection("x") != "" {
		t.Fatal("无存储时应返回空段")
	}
}

// TestTaskBriefUpstream REQ-655：子任务简报注入上游交付摘要（标题/摘要/产物路径），没有上游不输出该段。
func TestTaskBriefUpstream(t *testing.T) {
	task := &store.Task{Title: "T", Description: "目标D", Acceptance: []string{"A1"}}
	if b := taskBrief(task, nil); strings.Contains(b, "上游交付") {
		t.Fatalf("没有上游不应输出上游段:\n%s", b)
	}
	b := taskBrief(task, []store.UpstreamItem{
		{NodeID: "design", Title: "设计说明", Summary: "接口约定如下", Artifacts: []store.UpstreamArtifact{{Name: "design.md", Path: "docs/design.md"}}},
		{NodeID: "raw", Title: "未申报", Artifacts: []store.UpstreamArtifact{{Name: "仅名字"}}},
	})
	for _, want := range []string{"上游交付", "「设计说明」：接口约定如下（产物：docs/design.md）", "「未申报」：（未申报交付摘要）（产物：仅名字）"} {
		if !strings.Contains(b, want) {
			t.Fatalf("上游段缺 %q:\n%s", want, b)
		}
	}

	// 装配链：上游节点完成并落交付卡 → 下游子任务的指令含上游交付摘要
	st, parent := orchFixture(t)
	plan := &store.StagePlan{Split: true, Stages: []store.StageGate{
		{Name: "设计", Gate: store.GateConfirm, Subtasks: []store.StageSubtask{{ID: "design", Title: "设计说明", Goal: "g", Acceptance: []string{"x"}}}},
		{Name: "开发", Gate: store.GateConfirm, Subtasks: []store.StageSubtask{{ID: "build", Title: "实现", Goal: "g", Acceptance: []string{"x"}, DependsOn: []string{"design"}}}},
	}}
	if err := st.SetTaskPlan(parent.ID, plan); err != nil {
		t.Fatal(err)
	}
	created, err := st.FulfilPlanNodes(parent.ID, savedPlanOf(st, parent.ID), []store.PlanNodeRef{{Stage: 0, Index: 0}, {Stage: 1, Index: 0}})
	if err != nil {
		t.Fatal(err)
	}
	design, build := created[0], created[1]
	asm := &Assembler{Store: st}
	sc := assembleScope{Task: func() *store.Task { b, _ := st.GetTask(build.ID); return b }()}
	inst := asm.composeInstructionWithScope(&store.Agent{Name: "甲"}, sc)
	if strings.Contains(inst, "上游交付") {
		t.Fatalf("上游未完成时不应注入上游段:\n%s", inst)
	}
	for _, ev := range []store.TaskEvent{{Kind: store.EvStart}, {Kind: store.EvRunFinished, Reason: store.RunCompleted}, {Kind: store.EvUserConfirm}} {
		if _, _, err := st.ApplyTaskEvent(design.ID, ev, store.ActorSystem, "r"); err != nil {
			t.Fatal(err)
		}
	}
	_ = st.SetTaskDeliverable(design.ID, map[string]any{"run_id": "r", "summary": "定稿", "artifacts": []map[string]any{{"name": "d.md", "path": "docs/d.md"}}})
	buildTask := func() *store.Task { b, _ := st.GetTask(build.ID); return b }
	node, all, err := st.TaskPlanNode(buildTask())
	if err != nil || node == nil {
		t.Fatalf("取节点失败: %v %+v", err, node)
	}
	inst = asm.composeInstructionWithScope(&store.Agent{Name: "甲"}, assembleScope{Task: buildTask(), Upstream: store.UpstreamDeliverables(all, node)})
	if !strings.Contains(inst, "「设计说明」：定稿（产物：docs/d.md）") {
		t.Fatalf("子任务指令应含上游交付摘要:\n%s", inst)
	}
	// 父任务没有生效上游
	topNode, topAll, _ := st.TaskPlanNode(func() *store.Task { p, _ := st.GetTask(parent.ID); return p }())
	if topNode != nil || store.UpstreamDeliverables(topAll, topNode) != nil {
		t.Fatalf("顶层任务不应有上游: %+v", topNode)
	}
}
