package store

// REQ-642-c3b2/M450-c3b2 分层任务单测（124 号 §8 T7 清单）：计划校验四条（缺目标/缺验收/超量→
// 错误、split=false 无阶段）、阶段落实与阶段门（auto/confirm）、上卷规则、父子 work_dir 继承。

import (
	"strings"
	"testing"
)

func planFixture(st *Store, t *testing.T) *Task {
	t.Helper()
	agent, _ := st.CreateAgent(&Agent{Name: "编排者"})
	eng, _ := st.CreateEngineering(&Engineering{Name: "分层工程", DefaultAgentID: agent.ID})
	parent, err := st.CreateTask(&Task{EngineeringID: eng.ID, Title: "父任务", Description: "分层编排", AssigneeID: agent.ID, WorkDir: "D:/work/parent"})
	if err != nil {
		t.Fatal(err)
	}
	return parent
}

func testPlan() *StagePlan {
	sub := func(title, goal string) StageSubtask {
		return StageSubtask{Title: title, Goal: goal, Acceptance: []string{"有产出"}}
	}
	return &StagePlan{Complexity: "high", Split: true, Stages: []StageGate{
		{Name: "需求分析", Gate: GateConfirm, Subtasks: []StageSubtask{sub("分析", "产出需求说明")}},
		{Name: "开发", Gate: GateConfirm, Subtasks: []StageSubtask{sub("开发A", "完成模块A"), sub("开发B", "完成模块B")}},
		{Name: "验收", Gate: GateAuto, Subtasks: []StageSubtask{sub("验收", "产出测试报告")}},
	}}
}

func TestPlanValidation(t *testing.T) {
	// 合法计划
	if err := ValidatePlan(testPlan()); err != nil {
		t.Fatalf("合法计划不应报错: %v", err)
	}
	// split=false 无阶段
	low := &StagePlan{Split: false}
	if err := ValidatePlan(low); err != nil {
		t.Fatalf("低复杂度计划应合法: %v", err)
	}
	// split=false 带阶段 → 不合法
	bad := &StagePlan{Split: false, Stages: testPlan().Stages}
	if err := ValidatePlan(bad); err == nil {
		t.Fatal("split=false 带阶段应不合法")
	}
	// 缺 goal
	p := testPlan()
	p.Stages[0].Subtasks[0].Goal = ""
	if err := ValidatePlan(p); err == nil {
		t.Fatal("缺 goal 应报错")
	}
	// 缺验收标准
	p = testPlan()
	p.Stages[0].Subtasks[0].Acceptance = nil
	if err := ValidatePlan(p); err == nil {
		t.Fatal("缺验收标准应报错")
	}
	// 阶段超量（>8）
	p = testPlan()
	for i := 0; i < 9; i++ {
		p.Stages = append(p.Stages, p.Stages[0])
	}
	if err := ValidatePlan(p); err == nil {
		t.Fatal("阶段超量应报错")
	}
	// 单阶段子任务超量（>8）
	p = testPlan()
	for i := 0; i < 9; i++ {
		p.Stages[0].Subtasks = append(p.Stages[0].Subtasks, StageSubtask{Title: "x", Goal: "y", Acceptance: []string{"a"}})
	}
	if err := ValidatePlan(p); err == nil {
		t.Fatal("子任务超量应报错")
	}
	// gate 非法
	p = testPlan()
	p.Stages[0].Gate = "never"
	if err := ValidatePlan(p); err == nil {
		t.Fatal("gate 非法应报错")
	}
}

func TestStageLifecycle(t *testing.T) {
	st := newEngineeringTestStore(t)
	fx := seedTaskFixture(t, st)
	_ = fx
	parent, err := st.CreateTask(&Task{EngineeringID: fx.eng.ID, Title: "父任务", AssigneeID: fx.agent.ID})
	if err != nil {
		t.Fatal(err)
	}
	plan := testPlan()
	if err := st.SetTaskPlan(parent.ID, plan); err != nil {
		t.Fatal(err)
	}
	// 落实阶段 1（confirm 门→manual 子任务）
	created, err := st.FulfilPlanStage(parent, 1, plan.Stages[0].Subtasks, plan.Stages[0].Gate)
	if err != nil || len(created) != 1 {
		t.Fatalf("阶段 1 落实失真: n=%d err=%v", len(created), err)
	}
	sub1 := created[0]
	if sub1.ParentID != parent.ID || sub1.StageNo != 1 {
		t.Fatalf("子任务 parent_id/stage_no 失真: %+v", sub1)
	}
	if sub1.WorkDir != parent.WorkDir {
		t.Fatalf("子任务应继承父任务 work_dir: %q", sub1.WorkDir)
	}
	if sub1.ConfirmMode != ConfirmManual {
		t.Fatalf("confirm 门子任务应 manual: %s", sub1.ConfirmMode)
	}
	// 父 stage_no 已推进到 1
	p2, _ := st.GetTask(parent.ID)
	if p2.StageNo != 1 {
		t.Fatalf("父 stage_no 应=1: %d", p2.StageNo)
	}
	// 阶段未完成（子任务 todo）
	if done, _ := st.PlanStageDone(parent.ID, 1); done {
		t.Fatal("子任务 todo 时阶段不应完成")
	}
	// 子任务跑完 → manual 门=等你交付 → 用户确认 → done
	if _, _, err := st.ApplyTaskEvent(sub1.ID, TaskEvent{Kind: EvStart}, ActorUser, "r1"); err != nil {
		t.Fatal(err)
	}
	got, _, err := st.ApplyTaskEvent(sub1.ID, TaskEvent{Kind: EvRunFinished, Reason: RunCompleted}, ActorSystem, "r1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != TaskWaiting {
		t.Fatalf("manual 门子任务跑完应等你交付: %s", got.Status)
	}
	if _, _, err := st.ApplyTaskEvent(sub1.ID, TaskEvent{Kind: EvUserConfirm}, ActorUser, "r1"); err != nil {
		t.Fatal(err)
	}
	if done, _ := st.PlanStageDone(parent.ID, 1); !done {
		t.Fatal("子任务确认后阶段应完成")
	}
}

func TestStageAutoGate(t *testing.T) {
	st := newEngineeringTestStore(t)
	fx := seedTaskFixture(t, st)
	_ = fx
	parent, _ := st.CreateTask(&Task{EngineeringID: fx.eng.ID, Title: "自动门父任务", AssigneeID: fx.agent.ID})
	plan := testPlan()
	// 阶段 3 是 auto 门（REQ-654 起落实必须对应已落库的计划——门取自计划，入参不再决定）
	if err := st.SetTaskPlan(parent.ID, plan); err != nil {
		t.Fatal(err)
	}
	created, err := st.FulfilPlanStage(parent, 3, plan.Stages[2].Subtasks, plan.Stages[2].Gate)
	if err != nil || len(created) != 1 {
		t.Fatalf("阶段 3 落实失真: %v", err)
	}
	if created[0].ConfirmMode != ConfirmAuto {
		t.Fatalf("auto 门子任务应 confirm_mode=auto: %s", created[0].ConfirmMode)
	}
}

func TestRollupParentStatus(t *testing.T) {
	st := newEngineeringTestStore(t)
	fx := seedTaskFixture(t, st)
	_ = fx
	parent, _ := st.CreateTask(&Task{EngineeringID: fx.eng.ID, Title: "上卷父", AssigneeID: fx.agent.ID})
	mk := func(title string) *Task {
		tk, _ := st.CreateTask(&Task{EngineeringID: fx.eng.ID, Title: title, AssigneeID: fx.agent.ID, ParentID: parent.ID, StageNo: 1})
		return tk
	}
	c1 := mk("子1")
	c2 := mk("子2")

	// 无子任务变化：父不卷（todo 父在无进行中/等你的子任务时保持原态）
	if _, changed, _ := st.RollupParentStatus(parent.ID); changed {
		t.Fatal("全 todo 子任务不应触发上卷")
	}
	// 子任务进行中 → 父进行中
	if _, _, err := st.ApplyTaskEvent(c1.ID, TaskEvent{Kind: EvStart}, ActorUser, "r1"); err != nil {
		t.Fatal(err)
	}
	if _, changed, _ := st.RollupParentStatus(parent.ID); !changed {
		t.Fatal("子进行中应上卷")
	}
	if got, _ := st.GetTask(parent.ID); got.Status != TaskInProgress {
		t.Fatalf("父应进行中: %s", got.Status)
	}
	// 子任务等你 → 父等你（标出子任务标题）
	if _, _, err := st.ApplyTaskEvent(c1.ID, TaskEvent{Kind: EvSuspended, Wait: WaitQuestion}, ActorSystem, "r1"); err != nil {
		t.Fatal(err)
	}
	if _, changed, _ := st.RollupParentStatus(parent.ID); !changed {
		t.Fatal("子等你应上卷")
	}
	got, _ := st.GetTask(parent.ID)
	if got.Status != TaskWaiting || got.WaitingKind != WaitQuestion {
		t.Fatalf("父应等你: %s/%s", got.Status, got.WaitingKind)
	}
	logs, _ := st.ListTaskStatusLogs(parent.ID)
	if len(logs) > 0 && logs[len(logs)-1].Reason == "" {
		t.Fatal("上卷应带 reason（标出子任务）")
	}
	// 子任务取消 → 不再计入 → 剩余子任务 todo → 不卷（父保留上次卷到的等你……不对：c2 还没动）
	// 取消 c1 后只剩 c2（todo）→ 无 waiting/in_progress → 不卷
	if _, _, err := st.ApplyTaskEvent(c1.ID, TaskEvent{Kind: EvUserCancel}, ActorUser, ""); err != nil {
		t.Fatal(err)
	}
	if _, changed, _ := st.RollupParentStatus(parent.ID); changed {
		t.Fatal("剩余子任务 todo 时不应卷")
	}
	_ = c2
}

// TestTaskSkillIDAndWorkflowSeeds REQ-643 T8：task.skill_id 往返（建/改/读）＋种子工作流技能在库
// （迁移 097 幂等 seed——普通技能可改删，非 builtin）。
func TestTaskSkillIDAndWorkflowSeeds(t *testing.T) {
	st := newEngineeringTestStore(t)
	agent, _ := st.CreateAgent(&Agent{Name: "编排者"})
	eng, _ := st.CreateEngineering(&Engineering{Name: "分层工程", DefaultAgentID: agent.ID})
	parent, err := st.CreateTask(&Task{EngineeringID: eng.ID, Title: "父任务", AssigneeID: agent.ID, SkillID: "skill_wf_feature_dev"})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetTask(parent.ID)
	if got.SkillID != "skill_wf_feature_dev" {
		t.Fatalf("建任务应带上 skill_id: %q", got.SkillID)
	}
	// 改：todo 可改
	if _, err := st.UpdateTask(&Task{ID: parent.ID, Title: "父任务", SkillID: "skill_wf_research"}); err != nil {
		t.Fatalf("todo 改 skill_id 失败: %v", err)
	}
	if got, _ = st.GetTask(parent.ID); got.SkillID != "skill_wf_research" {
		t.Fatalf("改后 skill_id 失真: %q", got.SkillID)
	}
	// 种子工作流技能在库且非 builtin（可改删）
	sk, err := st.GetSkill("skill_wf_feature_dev")
	if err != nil {
		t.Fatalf("种子工作流技能不在库: %v", err)
	}
	if sk.Builtin || sk.Instruction == "" || !strings.Contains(sk.Instruction, "适用判断") {
		t.Fatalf("种子技能形态失真: builtin=%v instruction-len=%d", sk.Builtin, len(sk.Instruction))
	}
	for _, id := range []string{"skill_wf_research", "skill_wf_bugfix", "skill_wf_docs"} {
		if _, err := st.GetSkill(id); err != nil {
			t.Fatalf("种子技能 %s 不在库: %v", id, err)
		}
	}
}
