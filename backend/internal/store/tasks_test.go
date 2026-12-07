package store

// REQ-636-0ed0/M444-0ed0 任务实体单测：CRUD 往返、负责人规则、状态机转移表全分支、状态记录与级联、
// 任务计数尾列、删工程前置校验。零外部依赖。

import (
	"errors"
	"strings"
	"sync"
	"testing"
)

type taskFixture struct {
	eng           *Engineering
	agent, agent2 *Agent
	proj          *Project
}

// seedTaskFixture 建一个带默认智能体的工程、另一个智能体与一个项目（团队负责人用）。
func seedTaskFixture(t *testing.T, st *Store) taskFixture {
	t.Helper()
	agent, err := st.CreateAgent(&Agent{Name: "执行者"})
	if err != nil {
		t.Fatal(err)
	}
	agent2, err := st.CreateAgent(&Agent{Name: "备选"})
	if err != nil {
		t.Fatal(err)
	}
	eng, err := st.CreateEngineering(&Engineering{Name: "论文工程", DefaultAgentID: agent.ID})
	if err != nil {
		t.Fatal(err)
	}
	proj, err := st.CreateProject(&Project{Name: "研发团队"})
	if err != nil {
		t.Fatal(err)
	}
	return taskFixture{eng: eng, agent: agent, agent2: agent2, proj: proj}
}

func httpStatusOf(err error) int {
	var he *HTTPError
	if errors.As(err, &he) {
		return he.Status
	}
	return 0
}

func TestTaskCRUD(t *testing.T) {
	st := newEngineeringTestStore(t)
	fx := seedTaskFixture(t, st)

	// 新建：状态恒 todo、确认模式缺省 manual、负责人缺省=工程默认智能体
	got, err := st.CreateTask(&Task{EngineeringID: fx.eng.ID, Title: "写周报", Description: "汇总本周进展",
		Acceptance: []string{"有数据", "不超过一页"}, WorkDir: "D:/work/weekly"})
	if err != nil {
		t.Fatal(err)
	}
	if got.ID == "" || got.Status != TaskTodo || got.WaitingKind != "" || got.ConfirmMode != ConfirmManual ||
		got.AssigneeType != AssigneeAgent || got.AssigneeID != fx.agent.ID || got.ConversationID != "" ||
		got.Description != "汇总本周进展" || got.WorkDir != "D:/work/weekly" || len(got.Acceptance) != 2 || got.Acceptance[1] != "不超过一页" {
		t.Fatalf("创建往返失真: %+v", got)
	}
	if _, err := st.CreateTask(&Task{EngineeringID: fx.eng.ID, Title: "团队任务", AssigneeType: AssigneeProject, AssigneeID: fx.proj.ID, ConfirmMode: ConfirmAuto}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateTask(&Task{EngineeringID: fx.eng.ID, Title: "指定负责人", AssigneeID: fx.agent2.ID}); err != nil {
		t.Fatal(err)
	}

	// 校验：工程不存在 404；空标题/负责人不存在/类型非法/确认模式非法 400
	if _, err := st.CreateTask(&Task{EngineeringID: "nope", Title: "x"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("工程不存在应 404: %v", err)
	}
	for name, tk := range map[string]*Task{
		"空标题":     {EngineeringID: fx.eng.ID, Title: "   "},
		"负责人不存在":  {EngineeringID: fx.eng.ID, Title: "x", AssigneeID: "nope"},
		"负责人类型非法": {EngineeringID: fx.eng.ID, Title: "x", AssigneeType: "team", AssigneeID: fx.proj.ID},
		"团队不存在":   {EngineeringID: fx.eng.ID, Title: "x", AssigneeType: AssigneeProject, AssigneeID: "nope"},
		"确认模式非法":  {EngineeringID: fx.eng.ID, Title: "x", ConfirmMode: "never"},
		"父任务不存在":  {EngineeringID: fx.eng.ID, Title: "x", ParentID: "nope"},
	} {
		if _, err := st.CreateTask(tk); httpStatusOf(err) != 400 {
			t.Fatalf("%s应 400: %v", name, err)
		}
	}
	// 工程无默认智能体且未指定负责人 → 400
	bare, _ := st.CreateEngineering(&Engineering{Name: "无默认"})
	if _, err := st.CreateTask(&Task{EngineeringID: bare.ID, Title: "x"}); httpStatusOf(err) != 400 {
		t.Fatalf("无默认智能体应 400: %v", err)
	}

	// 列表过滤：按工程／状态／搜索（标题或描述，大小写不敏感）／只看顶层
	all, err := st.ListTasks(TaskFilter{EngineeringID: fx.eng.ID, TopLevel: true})
	if err != nil || len(all) != 3 {
		t.Fatalf("列表失真: n=%d err=%v", len(all), err)
	}
	byTitle, _ := st.ListTasks(TaskFilter{EngineeringID: fx.eng.ID, Query: "周报"})
	byDesc, _ := st.ListTasks(TaskFilter{EngineeringID: fx.eng.ID, Query: "进展"})
	if len(byTitle) != 1 || byTitle[0].ID != got.ID || len(byDesc) != 1 {
		t.Fatalf("搜索失真: 标题命中 %d 描述命中 %d", len(byTitle), len(byDesc))
	}
	if ts, _ := st.ListTasks(TaskFilter{Status: TaskInProgress}); len(ts) != 0 {
		t.Fatalf("按状态过滤失真: %d", len(ts))
	}
	child, err := st.CreateTask(&Task{EngineeringID: fx.eng.ID, Title: "子任务", ParentID: got.ID, StageNo: 1, Kind: "分析"})
	if err != nil {
		t.Fatal(err)
	}
	if child.ParentID != got.ID || child.StageNo != 1 || child.Kind != "分析" {
		t.Fatalf("预留列往返失真: %+v", child)
	}
	if tops, _ := st.ListTasks(TaskFilter{EngineeringID: fx.eng.ID, TopLevel: true}); len(tops) != 3 {
		t.Fatalf("看板口径不应含子任务: %d", len(tops))
	}
	if kids, _ := st.ListTasks(TaskFilter{ParentID: got.ID}); len(kids) != 1 || kids[0].ID != child.ID {
		t.Fatalf("子任务过滤失真: %+v", kids)
	}
	if every, _ := st.ListTasks(TaskFilter{}); len(every) != 4 {
		t.Fatalf("全量列表失真: %d", len(every))
	}

	// 更新：标题/描述/验收/目录全量覆盖；负责人两字段皆空=不改
	upd, err := st.UpdateTask(&Task{ID: got.ID, Title: "写月报", Acceptance: []string{"含图表"}, WorkDir: "D:/work/monthly"})
	if err != nil {
		t.Fatal(err)
	}
	if upd.Title != "写月报" || upd.Description != "" || upd.WorkDir != "D:/work/monthly" ||
		len(upd.Acceptance) != 1 || upd.AssigneeID != fx.agent.ID || upd.Status != TaskTodo {
		t.Fatalf("更新失真: %+v", upd)
	}
	if _, err := st.UpdateTask(&Task{ID: got.ID, Title: ""}); httpStatusOf(err) != 400 {
		t.Fatalf("更新空标题应 400: %v", err)
	}
	if _, err := st.UpdateTask(&Task{ID: "nope", Title: "x"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("更新不存在任务应 404: %v", err)
	}

	// 删除：评论与状态记录级联；不存在 404
	if _, err := st.CreateTaskComment(got.ID, "第一条", ""); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteTask(got.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetTask(got.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("删后应 404: %v", err)
	}
	if _, err := st.GetTask(child.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("父任务删除应级联子任务（parent_id ON DELETE CASCADE）: %v", err)
	}
	for _, table := range []string{"task_comment", "task_status_log"} {
		var n int
		if err := st.DB.QueryRow(`SELECT COUNT(*) FROM `+table+` WHERE task_id=?`, got.ID).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%s 应随任务级联删除: n=%d err=%v", table, n, err)
		}
	}
	if err := st.DeleteTask("nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("删不存在任务应 404: %v", err)
	}
}

// TestTaskAssigneeLockedAfterStart 负责人仅 todo 可改；进行中/等你的任务不可删（先取消）。
func TestTaskAssigneeLockedAfterStart(t *testing.T) {
	st := newEngineeringTestStore(t)
	fx := seedTaskFixture(t, st)
	task, err := st.CreateTask(&Task{EngineeringID: fx.eng.ID, Title: "改负责人", AssigneeID: fx.agent2.ID})
	if err != nil {
		t.Fatal(err)
	}
	if upd, err := st.UpdateTask(&Task{ID: task.ID, Title: task.Title, AssigneeID: fx.agent.ID}); err != nil || upd.AssigneeID != fx.agent.ID {
		t.Fatalf("todo 任务改负责人应生效: %+v %v", upd, err)
	}
	if moved, applied, err := st.ApplyTaskEvent(task.ID, TaskEvent{Kind: EvStart}, "user", ""); err != nil || !applied || moved.Status != TaskInProgress {
		t.Fatalf("启动应转进行中: %+v applied=%v err=%v", moved, applied, err)
	}
	if _, err := st.UpdateTask(&Task{ID: task.ID, Title: task.Title, AssigneeID: fx.agent2.ID}); httpStatusOf(err) != 400 {
		t.Fatalf("进行中改负责人应 400: %v", err)
	}
	if upd, err := st.UpdateTask(&Task{ID: task.ID, Title: "只改标题"}); err != nil || upd.AssigneeID != fx.agent.ID {
		t.Fatalf("不带负责人应保持原值: %+v %v", upd, err)
	}
	if err := st.DeleteTask(task.ID); httpStatusOf(err) != 409 {
		t.Fatalf("进行中任务删除应 409: %v", err)
	}
	if _, applied, _ := st.ApplyTaskEvent(task.ID, TaskEvent{Kind: EvUserCancel}, "user", ""); !applied {
		t.Fatal("取消应生效")
	}
	if err := st.DeleteTask(task.ID); err != nil {
		t.Fatalf("已取消任务应可删: %v", err)
	}
}

// TestNextStatus 转移表全分支（124 号 §4.2）。
func TestNextStatus(t *testing.T) {
	ev := func(k TaskEventKind, reason, wait string, delegates bool) TaskEvent {
		return TaskEvent{Kind: k, Reason: reason, Wait: wait, DelegatesRunning: delegates}
	}
	fin := func(reason string) TaskEvent { return TaskEvent{Kind: EvRunFinished, Reason: reason} }
	cases := []struct {
		name, cur, wait, mode string
		ev                    TaskEvent
		wantNext, wantKind    string
		wantReason            string
		wantOK                bool
	}{
		// 启动：待开始/等你 → 进行中；进行中无变化；终态吸收
		{"启动·待开始", TaskTodo, "", ConfirmManual, ev(EvStart, "", "", false), TaskInProgress, "", "started", true},
		{"启动·重试等你的任务", TaskWaiting, WaitFailed, ConfirmManual, ev(EvStart, "", "", false), TaskInProgress, "", "started", true},
		{"启动·进行中无变化", TaskInProgress, "", ConfirmManual, ev(EvStart, "", "", false), TaskInProgress, "", "", false},
		{"启动·已完成吸收", TaskDone, "", ConfirmManual, ev(EvStart, "", "", false), TaskDone, "", "", false},
		{"启动·已取消吸收", TaskCancelled, "", ConfirmManual, ev(EvStart, "", "", false), TaskCancelled, "", "", false},
		// run.started：幂等转进行中（答复后恢复/打回后再跑都落这里）
		{"run.started·待开始", TaskTodo, "", ConfirmManual, ev(EvRunStarted, "", "", false), TaskInProgress, "", "run_started", true},
		{"run.started·等你恢复", TaskWaiting, WaitQuestion, ConfirmManual, ev(EvRunStarted, "", "", false), TaskInProgress, "", "run_started", true},
		{"run.started·进行中幂等", TaskInProgress, "", ConfirmManual, ev(EvRunStarted, "", "", false), TaskInProgress, "", "", false},
		{"run.started·已完成吸收", TaskDone, "", ConfirmManual, ev(EvRunStarted, "", "", false), TaskDone, "", "", false},
		{"run.started·已取消吸收", TaskCancelled, "", ConfirmManual, ev(EvRunStarted, "", "", false), TaskCancelled, "", "", false},
		// 挂起：三类等待子类；同类重复挂起无变化
		{"挂起·等回答", TaskInProgress, "", ConfirmManual, ev(EvSuspended, "", WaitQuestion, false), TaskWaiting, WaitQuestion, "suspended", true},
		{"挂起·等审批", TaskTodo, "", ConfirmManual, ev(EvSuspended, "", WaitApproval, false), TaskWaiting, WaitApproval, "suspended", true},
		{"挂起·等裁决", TaskWaiting, WaitQuestion, ConfirmManual, ev(EvSuspended, "", WaitDecision, false), TaskWaiting, WaitDecision, "suspended", true},
		{"挂起·子类缺省回落等回答", TaskInProgress, "", ConfirmManual, ev(EvSuspended, "", "", false), TaskWaiting, WaitQuestion, "suspended", true},
		{"挂起·同类重复无变化", TaskWaiting, WaitQuestion, ConfirmManual, ev(EvSuspended, "", WaitQuestion, false), TaskWaiting, WaitQuestion, "", false},
		{"挂起·已完成吸收", TaskDone, "", ConfirmManual, ev(EvSuspended, "", WaitApproval, false), TaskDone, "", "", false},
		// 运行完成：人工确认 → 等你·待确认交付；自动确认 → 已完成；委派未结束 → 保持进行中
		{"完成·待确认交付", TaskInProgress, "", ConfirmManual, fin(RunCompleted), TaskWaiting, WaitDeliverable, RunCompleted, true},
		{"完成·未经启动直接完成", TaskTodo, "", ConfirmManual, fin(RunCompleted), TaskWaiting, WaitDeliverable, RunCompleted, true},
		{"完成·自动确认转已完成", TaskInProgress, "", ConfirmAuto, fin(RunCompleted), TaskDone, "", RunCompleted, true},
		{"完成·后台委派未结束", TaskInProgress, "", ConfirmManual, ev(EvRunFinished, RunCompleted, "", true), TaskInProgress, "", "", false},
		{"完成·委派未结束（自动确认同样等待）", TaskInProgress, "", ConfirmAuto, ev(EvRunFinished, RunCompleted, "", true), TaskInProgress, "", "", false},
		{"验证未通过", TaskInProgress, "", ConfirmManual, fin(RunVerifyFailed), TaskWaiting, WaitDeliverable, RunVerifyFailed, true},
		{"迭代上限", TaskInProgress, "", ConfirmManual, fin(RunMaxIterations), TaskWaiting, WaitDeliverable, RunMaxIterations, true},
		{"验证未通过·自动确认不豁免", TaskInProgress, "", ConfirmAuto, fin(RunVerifyFailed), TaskWaiting, WaitDeliverable, RunVerifyFailed, true},
		// 挂起终态 interrupted：按等待子类落等你
		{"中断·等审批", TaskInProgress, "", ConfirmManual, TaskEvent{Kind: EvRunFinished, Reason: RunInterrupted, Wait: WaitApproval}, TaskWaiting, WaitApproval, RunInterrupted, true},
		{"中断·子类缺省等回答", TaskInProgress, "", ConfirmManual, fin(RunInterrupted), TaskWaiting, WaitQuestion, RunInterrupted, true},
		{"中断·同类重复无变化", TaskWaiting, WaitQuestion, ConfirmManual, fin(RunInterrupted), TaskWaiting, WaitQuestion, "", false},
		// 失败/停止/暂停
		{"运行失败", TaskInProgress, "", ConfirmManual, fin(RunError), TaskWaiting, WaitFailed, RunError, true},
		{"停止回待开始", TaskInProgress, "", ConfirmManual, fin(RunStopped), TaskTodo, "", RunStopped, true},
		{"暂停回待开始", TaskWaiting, WaitApproval, ConfirmManual, fin(RunPaused), TaskTodo, "", RunPaused, true},
		{"停止·已待开始无变化", TaskTodo, "", ConfirmManual, fin(RunStopped), TaskTodo, "", "", false},
		{"终态·已完成吸收", TaskDone, "", ConfirmManual, fin(RunCompleted), TaskDone, "", "", false},
		{"终态·已取消吸收", TaskCancelled, "", ConfirmManual, fin(RunError), TaskCancelled, "", "", false},
		{"终态·未知原因不转移", TaskInProgress, "", ConfirmManual, fin("something_else"), TaskInProgress, "", "", false},
		// 自动回喂达上限
		{"回喂达上限", TaskInProgress, "", ConfirmManual, ev(EvWakeLimit, "", "", false), TaskWaiting, WaitFailed, "wake_limit", true},
		{"回喂达上限·已完成吸收", TaskDone, "", ConfirmManual, ev(EvWakeLimit, "", "", false), TaskDone, "", "", false},
		// 确认完成：仅 等你·待确认交付
		{"确认完成", TaskWaiting, WaitDeliverable, ConfirmManual, ev(EvUserConfirm, "", "", false), TaskDone, "", "confirmed", true},
		{"确认·等回答不可确认", TaskWaiting, WaitQuestion, ConfirmManual, ev(EvUserConfirm, "", "", false), TaskWaiting, WaitQuestion, "", false},
		{"确认·进行中不可确认", TaskInProgress, "", ConfirmManual, ev(EvUserConfirm, "", "", false), TaskInProgress, "", "", false},
		{"确认·运行失败不可确认", TaskWaiting, WaitFailed, ConfirmManual, ev(EvUserConfirm, "", "", false), TaskWaiting, WaitFailed, "", false},
		// 打回或追加要求：发起新运行
		{"打回", TaskWaiting, WaitDeliverable, ConfirmManual, ev(EvUserReject, "", "", false), TaskInProgress, "", "rejected", true},
		{"打回·失败任务重跑", TaskWaiting, WaitFailed, ConfirmManual, ev(EvUserReject, "", "", false), TaskInProgress, "", "rejected", true},
		{"追加要求·待开始", TaskTodo, "", ConfirmManual, ev(EvUserReject, "", "", false), TaskInProgress, "", "rejected", true},
		{"追加要求·进行中无变化", TaskInProgress, "", ConfirmManual, ev(EvUserReject, "", "", false), TaskInProgress, "", "", false},
		{"打回·已完成吸收", TaskDone, "", ConfirmManual, ev(EvUserReject, "", "", false), TaskDone, "", "", false},
		// 评论并触发（无活跃运行）
		{"评论触发·待开始", TaskTodo, "", ConfirmManual, ev(EvCommentTrigger, "", "", false), TaskInProgress, "", "comment", true},
		{"评论触发·等你", TaskWaiting, WaitDeliverable, ConfirmManual, ev(EvCommentTrigger, "", "", false), TaskInProgress, "", "comment", true},
		{"评论触发·进行中（steer 无状态变化）", TaskInProgress, "", ConfirmManual, ev(EvCommentTrigger, "", "", false), TaskInProgress, "", "", false},
		// 取消：任意 → 已取消；重复取消无变化
		{"取消·待开始", TaskTodo, "", ConfirmManual, ev(EvUserCancel, "", "", false), TaskCancelled, "", "cancelled", true},
		{"取消·进行中", TaskInProgress, "", ConfirmManual, ev(EvUserCancel, "", "", false), TaskCancelled, "", "cancelled", true},
		{"取消·等你", TaskWaiting, WaitApproval, ConfirmManual, ev(EvUserCancel, "", "", false), TaskCancelled, "", "cancelled", true},
		{"取消·已完成", TaskDone, "", ConfirmManual, ev(EvUserCancel, "", "", false), TaskCancelled, "", "cancelled", true},
		{"取消·重复", TaskCancelled, "", ConfirmManual, ev(EvUserCancel, "", "", false), TaskCancelled, "", "", false},
	}
	for _, c := range cases {
		next, kind, reason, ok := NextStatus(c.cur, c.wait, c.mode, c.ev)
		if next != c.wantNext || kind != c.wantKind || reason != c.wantReason || ok != c.wantOK {
			t.Errorf("%s: got (%s,%s,%s,%v) want (%s,%s,%s,%v)", c.name, next, kind, reason, ok, c.wantNext, c.wantKind, c.wantReason, c.wantOK)
		}
	}
}

// TestApplyTaskEventLifecycle 状态机走一遍完整生命周期：每次转移落一行状态记录，无转移不落。
func TestApplyTaskEventLifecycle(t *testing.T) {
	st := newEngineeringTestStore(t)
	fx := seedTaskFixture(t, st)
	if _, _, err := st.ApplyTaskEvent("nope", TaskEvent{Kind: EvStart}, "user", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("未知任务应 404: %v", err)
	}
	task, err := st.CreateTask(&Task{EngineeringID: fx.eng.ID, Title: "生命周期"})
	if err != nil {
		t.Fatal(err)
	}
	step := func(ev TaskEvent, actor, runID, wantStatus, wantKind string) {
		t.Helper()
		got, applied, err := st.ApplyTaskEvent(task.ID, ev, actor, runID)
		if err != nil || !applied {
			t.Fatalf("%v 应构成转移: applied=%v err=%v", ev.Kind, applied, err)
		}
		if got.Status != wantStatus || got.WaitingKind != wantKind {
			t.Fatalf("%v 后状态失真: %s/%s want %s/%s", ev.Kind, got.Status, got.WaitingKind, wantStatus, wantKind)
		}
	}
	step(TaskEvent{Kind: EvStart}, "user", "r1", TaskInProgress, "")
	step(TaskEvent{Kind: EvSuspended, Wait: WaitApproval}, "system", "r1", TaskWaiting, WaitApproval)
	step(TaskEvent{Kind: EvRunStarted}, "system", "r2", TaskInProgress, "")
	step(TaskEvent{Kind: EvRunFinished, Reason: RunCompleted}, "system", "r2", TaskWaiting, WaitDeliverable)
	if _, err := st.UpdateTask(&Task{ID: task.ID, Title: "改名"}); err != nil {
		t.Fatal(err) // 改字段不动状态
	}
	step(TaskEvent{Kind: EvUserConfirm}, "user", "", TaskDone, "")
	done, _ := st.GetTask(task.ID)
	if done.DoneAt == "" || done.CancelledAt != "" {
		t.Fatalf("已完成应记 done_at: %+v", done)
	}
	// 无转移事件：不落状态记录
	if _, applied, err := st.ApplyTaskEvent(task.ID, TaskEvent{Kind: EvRunStarted}, "system", "r9"); err != nil || applied {
		t.Fatalf("已完成后 run.started 不应转移: applied=%v err=%v", applied, err)
	}
	step(TaskEvent{Kind: EvUserCancel}, "user", "", TaskCancelled, "")
	cancelled, _ := st.GetTask(task.ID)
	if cancelled.CancelledAt == "" || cancelled.DoneAt != "" {
		t.Fatalf("已取消应记 cancelled_at 且清 done_at: %+v", cancelled)
	}

	logs, err := st.ListTaskStatusLogs(task.ID)
	if err != nil || len(logs) != 6 {
		t.Fatalf("状态记录应 6 行: n=%d err=%v", len(logs), err)
	}
	type row struct{ from, to, kind, reason, actor, run string }
	want := []row{
		{TaskTodo, TaskInProgress, "", "started", "user", "r1"},
		{TaskInProgress, TaskWaiting, WaitApproval, "suspended", "system", "r1"},
		{TaskWaiting, TaskInProgress, "", "run_started", "system", "r2"},
		{TaskInProgress, TaskWaiting, WaitDeliverable, RunCompleted, "system", "r2"},
		{TaskWaiting, TaskDone, "", "confirmed", "user", ""},
		{TaskDone, TaskCancelled, "", "cancelled", "user", ""},
	}
	for i, w := range want {
		l := logs[i]
		if l.FromStatus != w.from || l.ToStatus != w.to || l.WaitingKind != w.kind || l.Reason != w.reason || l.Actor != w.actor || l.RunID != w.run {
			t.Fatalf("状态记录第 %d 行失真: %+v want %+v", i, l, w)
		}
	}

	// 自动确认模式：运行完成直接进已完成
	auto, _ := st.CreateTask(&Task{EngineeringID: fx.eng.ID, Title: "问一句", ConfirmMode: ConfirmAuto})
	if got, applied, _ := st.ApplyTaskEvent(auto.ID, TaskEvent{Kind: EvStart}, "user", ""); !applied || got.Status != TaskInProgress {
		t.Fatalf("自动确认任务启动失真: %+v", got)
	}
	if got, applied, _ := st.ApplyTaskEvent(auto.ID, TaskEvent{Kind: EvRunFinished, Reason: RunCompleted}, "system", "r3"); !applied || got.Status != TaskDone {
		t.Fatalf("自动确认任务完成应直接已完成: %+v applied=%v", got, applied)
	}
}

// TestApplyTaskEventConcurrentGuard 并发两个互斥事件（都读到待开始）只落一个转移、一行状态记录——
// 条件更新按读到的状态把关，后到者不覆盖。
func TestApplyTaskEventConcurrentGuard(t *testing.T) {
	st := newEngineeringTestStore(t)
	fx := seedTaskFixture(t, st)
	for i := 0; i < 60; i++ {
		task, err := st.CreateTask(&Task{EngineeringID: fx.eng.ID, Title: "并发"})
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		start := make(chan struct{})
		applied := make([]bool, 2)
		for j, kind := range []TaskEventKind{EvStart, EvCommentTrigger} {
			wg.Add(1)
			go func(j int, kind TaskEventKind) {
				defer wg.Done()
				<-start
				_, ok, err := st.ApplyTaskEvent(task.ID, TaskEvent{Kind: kind}, "user", "")
				if err != nil {
					t.Error(err)
				}
				applied[j] = ok
			}(j, kind)
		}
		close(start)
		wg.Wait()
		if boolCount(applied) != 1 {
			t.Fatalf("第 %d 轮应恰有一个事件生效: %v", i, applied)
		}
		var rows int
		if err := st.DB.QueryRow(`SELECT COUNT(*) FROM task_status_log WHERE task_id=?`, task.ID).Scan(&rows); err != nil || rows != 1 {
			t.Fatalf("第 %d 轮状态记录应恰 1 行: rows=%d err=%v", i, rows, err)
		}
		if got, _ := st.GetTask(task.ID); got.Status != TaskInProgress {
			t.Fatalf("第 %d 轮终态应进行中: %s", i, got.Status)
		}
	}
}

func boolCount(bs []bool) int {
	n := 0
	for _, b := range bs {
		if b {
			n++
		}
	}
	return n
}

// TestTaskComments 评论往返与校验。
func TestTaskComments(t *testing.T) {
	st := newEngineeringTestStore(t)
	fx := seedTaskFixture(t, st)
	task, _ := st.CreateTask(&Task{EngineeringID: fx.eng.ID, Title: "带评论"})
	if _, err := st.CreateTaskComment(task.ID, "  ", ""); httpStatusOf(err) != 400 {
		t.Fatalf("空评论应 400: %v", err)
	}
	if _, err := st.CreateTaskComment("nope", "x", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("未知任务评论应 404: %v", err)
	}
	first, err := st.CreateTaskComment(task.ID, "先看需求", "")
	if err != nil {
		t.Fatal(err)
	}
	second, err := st.CreateTaskComment(task.ID, "顺手补个图", "run_1")
	if err != nil {
		t.Fatal(err)
	}
	if first.ID == "" || first.CreatedAt == "" || first.TaskID != task.ID {
		t.Fatalf("评论往返失真: %+v", first)
	}
	list, err := st.ListTaskComments(task.ID)
	if err != nil || len(list) != 2 || list[0].ID != first.ID || list[1].ID != second.ID || list[1].RunID != "run_1" || list[0].RunID != "" {
		t.Fatalf("评论列表失真: %+v err=%v", list, err)
	}
}

// TestEngineeringTaskCounts 任务计数尾列：只数顶层任务；未开始+进行中=active，等你=waiting；
// 过渡计数列照旧出数。
func TestEngineeringTaskCounts(t *testing.T) {
	st := newEngineeringTestStore(t)
	fx := seedTaskFixture(t, st)
	mk := func(title string) *Task {
		t.Helper()
		task, err := st.CreateTask(&Task{EngineeringID: fx.eng.ID, Title: title})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	to := func(task *Task, ev TaskEvent) {
		t.Helper()
		if _, applied, err := st.ApplyTaskEvent(task.ID, ev, "system", ""); err != nil || !applied {
			t.Fatalf("转移失败: %v applied=%v err=%v", ev.Kind, applied, err)
		}
	}
	parent := mk("父任务")
	mk("待开始1")
	mk("待开始2")
	to(mk("进行中"), TaskEvent{Kind: EvStart})
	to(mk("等你·审批"), TaskEvent{Kind: EvSuspended, Wait: WaitApproval})
	to(mk("等你·失败"), TaskEvent{Kind: EvRunFinished, Reason: RunError})
	done := mk("已完成")
	to(done, TaskEvent{Kind: EvStart})
	to(done, TaskEvent{Kind: EvRunFinished, Reason: RunCompleted})
	to(done, TaskEvent{Kind: EvUserConfirm})
	to(mk("已取消"), TaskEvent{Kind: EvUserCancel})
	// 子任务不进工程计数（父任务状态由子任务上卷，连子任务数会重复）
	if _, err := st.CreateTask(&Task{EngineeringID: fx.eng.ID, Title: "子任务", ParentID: parent.ID}); err != nil {
		t.Fatal(err)
	}
	other, _ := st.CreateEngineering(&Engineering{Name: "别的工程"})
	if _, err := st.CreateTask(&Task{EngineeringID: other.ID, Title: "别的工程任务", AssigneeID: fx.agent.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetProjectEngineering(fx.proj.ID, fx.eng.ID); err != nil {
		t.Fatal(err)
	}

	list, err := st.ListEngineerings()
	if err != nil || len(list) != 2 {
		t.Fatalf("工程列表失真: %v %v", list, err)
	}
	var got *Engineering
	for _, e := range list {
		if e.ID == fx.eng.ID {
			got = e
		}
		if e.ID == other.ID && (e.TaskActiveCount != 1 || e.TaskWaitingCount != 0) {
			t.Fatalf("别的工程计数失真: %+v", e)
		}
	}
	if got.TaskActiveCount != 4 || got.TaskWaitingCount != 2 {
		t.Fatalf("任务计数失真（顶层待开始 3〔含父任务〕+进行中 1=4，等你 2）: active=%d waiting=%d", got.TaskActiveCount, got.TaskWaitingCount)
	}
	// 过渡计数列（T6 随别名摘除前仍出数）
	if got.ProjectCount != 1 || got.ConvCount != 0 {
		t.Fatalf("过渡计数列失真: project=%d conv=%d", got.ProjectCount, got.ConvCount)
	}
	// 单行读不带计数
	one, _ := st.GetEngineering(fx.eng.ID)
	if one.TaskActiveCount != 0 || one.ProjectCount != 0 {
		t.Fatalf("单行读不应含计数: %+v", one)
	}
	if n, _ := st.CountUnfinishedTasks(fx.eng.ID); n != 7 { // todo 4+进行中 1+等你 2（含子任务）
		t.Fatalf("未完结任务数失真（应为 7）: %d", n)
	}
}

// TestDeleteEngineeringBlockedByUnfinishedTasks 删工程前置校验：有未完结任务拒绝 409，全完结后放行并级联。
func TestDeleteEngineeringBlockedByUnfinishedTasks(t *testing.T) {
	st := newEngineeringTestStore(t)
	fx := seedTaskFixture(t, st)
	a, _ := st.CreateTask(&Task{EngineeringID: fx.eng.ID, Title: "A"})
	err := st.DeleteEngineering(fx.eng.ID)
	if httpStatusOf(err) != 409 || !strings.Contains(err.Error(), "1 unfinished") {
		t.Fatalf("有未完结任务应 409 并带数量: %v", err)
	}
	b, _ := st.CreateTask(&Task{EngineeringID: fx.eng.ID, Title: "B"})
	if _, _, err := st.ApplyTaskEvent(b.ID, TaskEvent{Kind: EvUserCancel}, "user", ""); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteEngineering(fx.eng.ID); httpStatusOf(err) != 409 {
		t.Fatalf("仍有待开始任务应 409: %v", err)
	}
	if _, _, err := st.ApplyTaskEvent(a.ID, TaskEvent{Kind: EvUserCancel}, "user", ""); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteEngineering(fx.eng.ID); err != nil {
		t.Fatalf("任务全部完结后应可删: %v", err)
	}
	var n int
	if err := st.DB.QueryRow(`SELECT COUNT(*) FROM task`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("已完结任务应随工程级联删除: n=%d err=%v", n, err)
	}
}
