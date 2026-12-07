package store

// REQ-637-6740/M445-6740 任务运行联动数据面单测：会话绑定（双向指针同事务、幂等、悬空校验）、
// 会话列表过滤（智能体任务会话剔除）、启动对账（重启掐断的进行中任务回退）、运行挂起子类映射、
// 改绑智能体。零外部依赖。

import (
	"errors"
	"testing"
)

func TestBindTaskConversation(t *testing.T) {
	st := newEngineeringTestStore(t)
	fx := seedTaskFixture(t, st)
	task, err := st.CreateTask(&Task{EngineeringID: fx.eng.ID, Title: "绑定"})
	if err != nil {
		t.Fatal(err)
	}
	conv, err := st.CreateConversation(&Conversation{Scope: "agent", AgentID: &fx.agent.ID, EngineeringID: &fx.eng.ID, Title: task.Title})
	if err != nil {
		t.Fatal(err)
	}

	// 首次绑定：任务侧与会话侧指针同时落定
	got, bound, err := st.BindTaskConversation(task.ID, conv.ID)
	if err != nil || !bound || got.ConversationID != conv.ID {
		t.Fatalf("首次绑定失真: bound=%v err=%v conv=%q", bound, err, got.ConversationID)
	}
	c, err := st.GetConversation(conv.ID)
	if err != nil || c.TaskID == nil || *c.TaskID != task.ID {
		t.Fatalf("会话侧反向指针缺失: %+v err=%v", c, err)
	}

	// 再次绑定：以先绑上者为准，后来者不覆盖
	other, err := st.CreateConversation(&Conversation{Scope: "agent", AgentID: &fx.agent.ID, Title: "后来者"})
	if err != nil {
		t.Fatal(err)
	}
	got2, bound2, err := st.BindTaskConversation(task.ID, other.ID)
	if err != nil || bound2 || got2.ConversationID != conv.ID {
		t.Fatalf("重复绑定应不改: bound=%v conv=%q err=%v", bound2, got2.ConversationID, err)
	}
	if c2, _ := st.GetConversation(other.ID); c2.TaskID != nil {
		t.Fatalf("后来者会话不应被绑: %+v", c2)
	}

	// 会话不存在：404 且不留悬空 conversation_id
	task3, err := st.CreateTask(&Task{EngineeringID: fx.eng.ID, Title: "悬空"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.BindTaskConversation(task3.ID, "nope-conv"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("会话不存在应 ErrNotFound: %v", err)
	}
	if got, _ := st.GetTask(task3.ID); got.ConversationID != "" {
		t.Fatalf("绑定失败不应留悬空指针: %q", got.ConversationID)
	}
	if _, _, err := st.BindTaskConversation("nope-task", conv.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("任务不存在应 ErrNotFound: %v", err)
	}

	// 绑定会话被删：任务侧指针同步清空（下次启动重建）
	if err := st.DeleteConversation(conv.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetTask(task.ID); got.ConversationID != "" {
		t.Fatalf("会话删除后任务侧指针应清空: %q", got.ConversationID)
	}
}

func TestListConversationsExcludeTaskBound(t *testing.T) {
	st := newEngineeringTestStore(t)
	fx := seedTaskFixture(t, st)
	task, err := st.CreateTask(&Task{EngineeringID: fx.eng.ID, Title: "任务会话"})
	if err != nil {
		t.Fatal(err)
	}
	// 三类会话：普通直聊、智能体任务会话、团队任务会话（项目会话形态——T5 启用，过滤规则现在就定）
	plain, _ := st.CreateConversation(&Conversation{Scope: "agent", AgentID: &fx.agent.ID, Title: "直聊"})
	bound, _ := st.CreateConversation(&Conversation{Scope: "agent", AgentID: &fx.agent.ID, EngineeringID: &fx.eng.ID, Title: "任务"})
	team, _ := st.CreateConversation(&Conversation{Scope: "project", ProjectID: &fx.proj.ID, Title: "团队"})
	if _, _, err := st.BindTaskConversation(task.ID, bound.ID); err != nil {
		t.Fatal(err)
	}
	// 团队任务会话：项目会话＋task_id（直接落库模拟 T5 绑定形态）
	if _, err := st.DB.Exec(`UPDATE conversation SET task_id=? WHERE id=?`, task.ID, team.ID); err != nil {
		t.Fatal(err)
	}

	ids := func(convs []*Conversation) map[string]bool {
		m := map[string]bool{}
		for _, c := range convs {
			m[c.ID] = true
		}
		return m
	}
	all, err := st.ListConversations(ConversationFilter{})
	if err != nil || len(ids(all)) != 3 {
		t.Fatalf("不过滤应 3 行: n=%d err=%v", len(all), err)
	}
	filtered, err := st.ListConversations(ConversationFilter{ExcludeTaskBound: true})
	got := ids(filtered)
	if err != nil || len(got) != 2 || !got[plain.ID] || !got[team.ID] || got[bound.ID] {
		t.Fatalf("应只剔除智能体任务会话: %v err=%v", got, err)
	}
	// 与其他过滤条件可叠加
	eng, err := st.ListConversations(ConversationFilter{EngineeringID: fx.eng.ID, ExcludeTaskBound: true})
	if err != nil || len(eng) != 0 { // bound 是该工程下唯一的智能体会话
		t.Fatalf("叠加过滤失真: n=%d err=%v", len(eng), err)
	}
}

func TestReconcileInterruptedTaskRuns(t *testing.T) {
	st := newEngineeringTestStore(t)
	fx := seedTaskFixture(t, st)
	mk := func(title string) *Task {
		tk, err := st.CreateTask(&Task{EngineeringID: fx.eng.ID, Title: title})
		if err != nil {
			t.Fatal(err)
		}
		return tk
	}
	running := mk("进行中")
	waiting := mk("等你")
	todo := mk("待开始")
	done := mk("已完成")
	if _, _, err := st.ApplyTaskEvent(running.ID, TaskEvent{Kind: EvStart}, ActorUser, "r1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.ApplyTaskEvent(waiting.ID, TaskEvent{Kind: EvStart}, ActorUser, "r1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.ApplyTaskEvent(waiting.ID, TaskEvent{Kind: EvSuspended, Wait: WaitQuestion}, ActorSystem, "r1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.ApplyTaskEvent(done.ID, TaskEvent{Kind: EvStart}, ActorUser, "r1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.ApplyTaskEvent(done.ID, TaskEvent{Kind: EvRunFinished, Reason: RunCompleted}, ActorSystem, "r1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.ApplyTaskEvent(done.ID, TaskEvent{Kind: EvUserConfirm}, ActorUser, ""); err != nil {
		t.Fatal(err)
	}

	n, err := st.ReconcileInterruptedTaskRuns()
	if err != nil || n != 1 {
		t.Fatalf("应只回退 1 个进行中任务: n=%d err=%v", n, err)
	}
	for id, want := range map[string]string{running.ID: TaskTodo, waiting.ID: TaskWaiting, todo.ID: TaskTodo, done.ID: TaskDone} {
		if got, _ := st.GetTask(id); got.Status != want {
			t.Fatalf("任务 %s 对账后状态 %s，期望 %s", id, got.Status, want)
		}
	}
	logs, err := st.ListTaskStatusLogs(running.ID)
	if err != nil || len(logs) != 2 {
		t.Fatalf("状态记录应 2 行: n=%d err=%v", len(logs), err)
	}
	last := logs[1]
	if last.FromStatus != TaskInProgress || last.ToStatus != TaskTodo || last.Reason != "service_restart" || last.Actor != ActorSystem {
		t.Fatalf("对账状态记录失真: %+v", last)
	}
	// 幂等：二次对账无变化
	if n, err := st.ReconcileInterruptedTaskRuns(); err != nil || n != 0 {
		t.Fatalf("二次对账应 0: n=%d err=%v", n, err)
	}
}

func TestWaitKindOfRunInterrupt(t *testing.T) {
	for in, want := range map[string]string{
		"ask_human": WaitQuestion, "approval": WaitApproval, "conflict": WaitDecision,
		"": WaitQuestion, "unknown": WaitQuestion,
	} {
		if got := WaitKindOfRunInterrupt(in); got != want {
			t.Fatalf("%q → %s，期望 %s", in, got, want)
		}
	}
}

func TestSetConversationAgent(t *testing.T) {
	st := newEngineeringTestStore(t)
	fx := seedTaskFixture(t, st)
	conv, err := st.CreateConversation(&Conversation{Scope: "agent", AgentID: &fx.agent.ID, Title: "改绑"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetConversationAgent(conv.ID, fx.agent2.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetConversation(conv.ID); got.AgentID == nil || *got.AgentID != fx.agent2.ID {
		t.Fatalf("改绑失真: %+v", got.AgentID)
	}
	proj, _ := st.CreateConversation(&Conversation{Scope: "project", ProjectID: &fx.proj.ID, Title: "团队"})
	if err := st.SetConversationAgent(proj.ID, fx.agent2.ID); httpStatusOf(err) != 400 {
		t.Fatalf("项目会话不可改绑: %v", err)
	}
	if err := st.SetConversationAgent("nope", fx.agent2.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("未知会话应 404: %v", err)
	}
}
