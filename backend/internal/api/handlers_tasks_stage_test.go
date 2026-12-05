package api

// REQ-642-c3b2/M450-c3b2 分层任务端点单测（124 号 §4.8）：子任务按阶段分组、路线图确认（服务端
// 落实第一阶段＋启动＋父回进行中；可带修订计划；无计划/状态不符 409）、打回（父回进行中＋时间线
// 评论＋编排器重出）、阶段门检测（非末阶段唤醒编排器去重＋计数、末阶段整体确认）。
// 运行发起走 detached goroutine——无模型装配失败→run.error 补记→任务回执等你·失败（断言轮询终态）。

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// stageFixture 最小 Server＋工程/智能体/父任务（计划已落列）。
func stageFixture(t *testing.T) (*Server, func(method, url string, body any) (int, string, any), *store.Task, *store.Agent) {
	t.Helper()
	srv, mux := newTaskRunAPIClient(t)
	agent, _ := srv.Store.CreateAgent(&store.Agent{Name: "编排者"})
	eng, _ := srv.Store.CreateEngineering(&store.Engineering{Name: "分层工程", DefaultAgentID: agent.ID})
	parent, err := srv.Store.CreateTask(&store.Task{EngineeringID: eng.ID, Title: "父任务", AssigneeID: agent.ID})
	if err != nil {
		t.Fatal(err)
	}
	plan := testStagePlan()
	if err := srv.Store.SetTaskPlan(parent.ID, plan); err != nil {
		t.Fatal(err)
	}
	return srv, func(method, url string, body any) (int, string, any) {
		return doJSON(t, mux, method, url, body)
	}, parent, agent
}

// testStagePlan 两阶段计划：阶段 1 confirm 门（单子任务）、阶段 2 auto 门（末阶段）。
func testStagePlan() *store.StagePlan {
	return &store.StagePlan{Complexity: "high", Split: true, Stages: []store.StageGate{
		{Name: "分析", Gate: store.GateConfirm, Subtasks: []store.StageSubtask{
			{Title: "分析子任务", Goal: "产出需求说明", Acceptance: []string{"有产出"}},
		}},
		{Name: "验收", Gate: store.GateAuto, Subtasks: []store.StageSubtask{
			{Title: "验收子任务", Goal: "产出测试报告", Acceptance: []string{"报告落盘"}},
		}},
	}}
}

func TestTaskChildrenStages(t *testing.T) {
	srv, do, parent, _ := stageFixture(t)
	// 无子任务：空分组
	if code, _, body := do("GET", "/api/tasks/"+parent.ID+"/children", nil); code != 200 {
		t.Fatalf("children 应 200: %d %v", code, body)
	} else if m, ok := body.(map[string]any); !ok || m["total"].(float64) != 0 {
		t.Fatalf("无子任务应 total=0: %v", body)
	}
	// 落实两阶段子任务（跨阶段乱序建——验证按 stage_no 分组）
	for _, sn := range []int{2, 1} {
		if _, err := srv.Store.FulfilPlanStage(parent, sn, testStagePlan().Stages[sn-1].Subtasks, testStagePlan().Stages[sn-1].Gate); err != nil {
			t.Fatal(err)
		}
	}
	code, _, body := do("GET", "/api/tasks/"+parent.ID+"/children", nil)
	if code != 200 {
		t.Fatalf("children 应 200: %d", code)
	}
	raw, _ := json.Marshal(body)
	var resp struct {
		Groups []struct {
			StageNo int           `json:"stage_no"`
			Gate    string        `json:"gate"`
			Name    string        `json:"name"`
			Tasks   []*store.Task `json:"tasks"`
		} `json:"groups"`
		Total int `json:"total"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Total != 2 || len(resp.Groups) != 2 {
		t.Fatalf("应两组共 2 子任务: %+v", resp)
	}
	if resp.Groups[0].StageNo != 1 || resp.Groups[0].Gate != store.GateConfirm || resp.Groups[0].Name != "分析" {
		t.Fatalf("组 1 元数据失真: %+v", resp.Groups[0])
	}
	if len(resp.Groups[0].Tasks) != 1 || resp.Groups[0].Tasks[0].Title != "分析子任务" {
		t.Fatalf("组 1 子任务失真: %+v", resp.Groups[0].Tasks)
	}
	if resp.Groups[1].Gate != store.GateAuto || resp.Groups[1].Name != "验收" {
		t.Fatalf("组 2 元数据失真: %+v", resp.Groups[1])
	}
}

func TestTaskPlanConfirm(t *testing.T) {
	srv, do, parent, _ := stageFixture(t)
	// 无计划任务 → 409
	other, err := srv.Store.CreateTask(&store.Task{EngineeringID: parent.EngineeringID, Title: "无计划", AssigneeID: parent.AssigneeID})
	if err != nil {
		t.Fatal(err)
	}
	if code, _, _ := do("POST", "/api/tasks/"+other.ID+"/plan/confirm", nil); code != 409 {
		t.Fatalf("无计划确认应 409: %d", code)
	}
	// 确认：落实阶段 1＋父回进行中＋stage_no 推进
	code, _, body := do("POST", "/api/tasks/"+parent.ID+"/plan/confirm", nil)
	if code != 200 {
		t.Fatalf("确认应 200: %d %v", code, body)
	}
	if m := body.(map[string]any); m["started"].(float64) != 1 || m["stage_no"].(float64) != 1 {
		t.Fatalf("确认回执失真: %v", body)
	}
	got, _ := srv.Store.GetTask(parent.ID)
	if got.Status != store.TaskInProgress || got.StageNo != 1 {
		t.Fatalf("父任务应进行中且 stage_no=1: %s/%d", got.Status, got.StageNo)
	}
	subs, _ := srv.Store.StageSubtasks(parent.ID, 1)
	if len(subs) != 1 || subs[0].ConfirmMode != store.ConfirmManual || subs[0].WorkDir != "" {
		t.Fatalf("阶段 1 子任务落实失真: %+v", subs)
	}
	// detached 启动（无模型→装配失败）→ 子任务回执等你·失败
	deadline := time.Now().Add(5 * time.Second)
	for {
		if s, _ := srv.Store.GetTask(subs[0].ID); s.Status == store.TaskWaiting && s.WaitingKind == store.WaitFailed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("子任务应经启动失败回执等你·失败: %+v", subs[0])
		}
		time.Sleep(50 * time.Millisecond)
	}
	// 再确认：状态已非 todo/waiting·decision → 409
	if code, _, _ := do("POST", "/api/tasks/"+parent.ID+"/plan/confirm", nil); code != 409 {
		t.Fatalf("重复确认应 409: %d", code)
	}
}

func TestTaskPlanConfirmRevision(t *testing.T) {
	srv, do, parent, _ := stageFixture(t)
	// 修订计划：改子任务标题与门（auto）
	plan := testStagePlan()
	plan.Stages[0].Subtasks[0].Title = "修订后的分析"
	plan.Stages[0].Gate = store.GateAuto
	code, _, body := do("POST", "/api/tasks/"+parent.ID+"/plan/confirm", map[string]any{"plan": plan})
	if code != 200 {
		t.Fatalf("修订确认应 200: %d %v", code, body)
	}
	subs, _ := srv.Store.StageSubtasks(parent.ID, 1)
	if len(subs) != 1 || subs[0].Title != "修订后的分析" || subs[0].ConfirmMode != store.ConfirmAuto {
		t.Fatalf("修订计划应生效: %+v", subs)
	}
	// 落列的计划同步更新
	got, _ := srv.Store.GetTask(parent.ID)
	saved, _ := store.ParseStagePlan(got.Plan)
	if saved == nil || saved.Stages[0].Subtasks[0].Title != "修订后的分析" {
		t.Fatalf("落列计划应随修订覆盖: %s", string(got.Plan))
	}
}

func TestTaskPlanReject(t *testing.T) {
	srv, do, parent, _ := stageFixture(t)
	// 无计划任务打回 → 409
	noPlan, err := srv.Store.CreateTask(&store.Task{EngineeringID: parent.EngineeringID, Title: "无计划", AssigneeID: parent.AssigneeID})
	if err != nil {
		t.Fatal(err)
	}
	if code, _, _ := do("POST", "/api/tasks/"+noPlan.ID+"/plan/reject", map[string]any{}); code != 409 {
		t.Fatalf("无计划打回应 409: %d", code)
	}
	// 待确认（waiting·decision）＋绑定会话 → 打回：父回进行中＋评论，随后编排器唤醒运行失败回执等你·失败
	if _, _, err := srv.Store.ApplyTaskEvent(parent.ID, store.TaskEvent{Kind: store.EvSuspended, Wait: store.WaitDecision}, store.ActorSystem, ""); err != nil {
		t.Fatal(err)
	}
	conv, err := srv.Store.CreateConversation(&store.Conversation{Scope: "agent", AgentID: &parent.AssigneeID, Title: parent.Title})
	if err != nil {
		t.Fatal(err)
	}
	if _, bound, err := srv.Store.BindTaskConversation(parent.ID, conv.ID); err != nil || !bound {
		t.Fatalf("绑定失败: %v", err)
	}
	if code, _, _ := do("POST", "/api/tasks/"+parent.ID+"/plan/reject", map[string]any{"content": "阶段太粗"}); code != 200 {
		t.Fatalf("打回应 200: %d", code)
	}
	got, _ := srv.Store.GetTask(parent.ID)
	if got.Status != store.TaskInProgress {
		t.Fatalf("打回后父任务应进行中: %s", got.Status)
	}
	comments, _ := srv.Store.ListTaskComments(parent.ID)
	if len(comments) != 1 || comments[0].Content != "阶段太粗" {
		t.Fatalf("打回理由应进时间线: %+v", comments)
	}
	// detached 编排器唤醒（无模型→装配失败）→ 父任务回执等你·失败
	deadline := time.Now().Add(5 * time.Second)
	for {
		if s, _ := srv.Store.GetTask(parent.ID); s.Status == store.TaskWaiting && s.WaitingKind == store.WaitFailed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("打回应触发编排器重出（运行失败回执）: %+v", got)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestStageGateCheck(t *testing.T) {
	srv, _, parent, _ := stageFixture(t)
	// 绑定父会话（阶段门唤醒目标）
	conv, err := srv.Store.CreateConversation(&store.Conversation{Scope: "agent", AgentID: &parent.AssigneeID, Title: parent.Title})
	if err != nil {
		t.Fatal(err)
	}
	if _, bound, err := srv.Store.BindTaskConversation(parent.ID, conv.ID); err != nil || !bound {
		t.Fatalf("绑定失败: %v", err)
	}
	// 落实阶段 1 子任务并推进到 done（confirm 门：跑完等你→用户确认）
	created, err := srv.Store.FulfilPlanStage(parent, 1, testStagePlan().Stages[0].Subtasks, store.GateConfirm)
	if err != nil {
		t.Fatal(err)
	}
	sub := created[0]
	if _, _, err := srv.Store.ApplyTaskEvent(sub.ID, store.TaskEvent{Kind: store.EvStart}, store.ActorUser, "r1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := srv.Store.ApplyTaskEvent(sub.ID, store.TaskEvent{Kind: store.EvRunFinished, Reason: store.RunCompleted}, store.ActorSystem, "r1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := srv.Store.ApplyTaskEvent(sub.ID, store.TaskEvent{Kind: store.EvUserConfirm}, store.ActorUser, "r1"); err != nil {
		t.Fatal(err)
	}
	// 非末阶段完成 → 编排器唤醒（计数 +1＋detached 运行失败→父任务回执等你·失败）
	srv.stageGateCheck(sub)
	if got, _ := srv.Store.GetTask(parent.ID); got.WakeCount != 1 {
		t.Fatalf("阶段完成应唤醒编排器（计数 +1）: %d", got.WakeCount)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if s, _ := srv.Store.GetTask(parent.ID); s.Status == store.TaskWaiting && s.WaitingKind == store.WaitFailed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("阶段门唤醒应发起编排器运行: %+v", parent)
		}
		time.Sleep(50 * time.Millisecond)
	}
	// 末阶段完成 → 父任务 waiting·deliverable 整体确认（不经唤醒）
	parent2, err := srv.Store.CreateTask(&store.Task{EngineeringID: parent.EngineeringID, Title: "末阶段父", AssigneeID: parent.AssigneeID})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Store.SetTaskPlan(parent2.ID, testStagePlan()); err != nil {
		t.Fatal(err)
	}
	created2, err := srv.Store.FulfilPlanStage(parent2, 2, testStagePlan().Stages[1].Subtasks, store.GateAuto)
	if err != nil {
		t.Fatal(err)
	}
	sub2 := created2[0]
	if _, _, err := srv.Store.ApplyTaskEvent(sub2.ID, store.TaskEvent{Kind: store.EvStart}, store.ActorUser, "r2"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := srv.Store.ApplyTaskEvent(sub2.ID, store.TaskEvent{Kind: store.EvRunFinished, Reason: store.RunCompleted}, store.ActorSystem, "r2"); err != nil {
		t.Fatal(err)
	}
	srv.stageGateCheck(sub2)
	got2, _ := srv.Store.GetTask(parent2.ID)
	if got2.Status != store.TaskWaiting || got2.WaitingKind != store.WaitDeliverable {
		t.Fatalf("末阶段完成应整体确认: %s/%s", got2.Status, got2.WaitingKind)
	}
}

// TestTaskDistill REQ-643 T8：沉淀为工作流技能草稿——守卫（子任务/无计划/未完成 409）＋
// 草稿内容（实际阶段与门＋已落实子任务形态＋拆分指引）。
func TestTaskDistill(t *testing.T) {
	srv, do, parent, _ := stageFixture(t)
	// 守卫：未完成（todo）→ 409
	if code, _, _ := do("POST", "/api/tasks/"+parent.ID+"/distill", nil); code != 409 {
		t.Fatalf("未完成任务沉淀应 409: %d", code)
	}
	// 守卫：无计划任务 → 409
	noPlan, err := srv.Store.CreateTask(&store.Task{EngineeringID: parent.EngineeringID, Title: "无计划", AssigneeID: parent.AssigneeID})
	if err != nil {
		t.Fatal(err)
	}
	if code, _, _ := do("POST", "/api/tasks/"+noPlan.ID+"/distill", nil); code != 409 {
		t.Fatalf("无计划沉淀应 409: %d", code)
	}
	// 走完整链：落实阶段 1 子任务并到 done，父任务整体确认→done
	tp := testStagePlan()
	created, err := srv.Store.FulfilPlanStage(parent, 1, tp.Stages[0].Subtasks, tp.Stages[0].Gate)
	if err != nil {
		t.Fatal(err)
	}
	sub := created[0]
	if _, _, err := srv.Store.ApplyTaskEvent(sub.ID, store.TaskEvent{Kind: store.EvStart}, store.ActorUser, "r1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := srv.Store.ApplyTaskEvent(sub.ID, store.TaskEvent{Kind: store.EvRunFinished, Reason: store.RunCompleted}, store.ActorSystem, "r1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := srv.Store.ApplyTaskEvent(sub.ID, store.TaskEvent{Kind: store.EvUserConfirm}, store.ActorUser, "r1"); err != nil {
		t.Fatal(err)
	}
	// 单测不经观察器/阶段门——父任务直接推到等你·交付（deliverable 等待子类只经运行转移落，
	// EvSuspended 会归一为 question——用 CommitTaskTransition 直推）再整体确认
	cur, _ := srv.Store.GetTask(parent.ID)
	if _, _, err := srv.Store.CommitTaskTransition(cur, store.TaskWaiting, store.WaitDeliverable, "test", store.ActorSystem, "r2"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := srv.Store.ApplyTaskEvent(parent.ID, store.TaskEvent{Kind: store.EvUserConfirm}, store.ActorUser, "r2"); err != nil {
		t.Fatal(err)
	}
	// 守卫：子任务沉淀 → 409
	if code, _, _ := do("POST", "/api/tasks/"+sub.ID+"/distill", nil); code != 409 {
		t.Fatalf("子任务沉淀应 409: %d", code)
	}
	// 正常：草稿带实际阶段/门/子任务形态
	code, _, body := do("POST", "/api/tasks/"+parent.ID+"/distill", nil)
	if code != 200 {
		t.Fatalf("沉淀应 200: %d %v", code, body)
	}
	raw, _ := json.Marshal(body)
	var draft struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Instruction string `json:"instruction"`
	}
	if err := json.Unmarshal(raw, &draft); err != nil {
		t.Fatal(err)
	}
	if draft.Name == "" || len(draft.Instruction) == 0 {
		t.Fatalf("草稿失真: %+v", draft)
	}
	for _, want := range []string{"父任务 工作流", "适用判断", "分析（门=confirm）", "分析子任务", "复杂度"} {
		if !strings.Contains(draft.Name+draft.Instruction, want) {
			t.Fatalf("草稿缺 %q: %s", want, draft.Instruction[:min(len(draft.Instruction), 300)])
		}
	}
}
