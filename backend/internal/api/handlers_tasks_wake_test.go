package api

// REQ-640-e9c6/M448-e9c6 协调者自动回喂四规则单测（124 号 §4.6）：仅任务会话启用（存量零变化）、
// running 委派不动、wake_count 上限转等你·失败、正常回喂计数并尝试发起协调者运行。
// 运行发起走 detached goroutine——断言轮询终态；无模型装配失败→run.error 补记→任务等你·失败。

import (
	"testing"
	"time"

	"github.com/ontoagents/ontoagents/backend/internal/chat"
	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// wakeFixture 带 Delegates（回喂回调已接 wakeTaskCoordinator）的最小 Server。
func wakeFixture(t *testing.T) (*Server, func(method, url string, body any) (int, string, any)) {
	t.Helper()
	srv, mux := newTaskRunAPIClient(t)
	srv.Delegates = chat.NewDelegateManager(srv.Store)
	srv.Delegates.StopRun = srv.Chat.Stop
	srv.Delegates.OnParentIdle = srv.wakeTaskCoordinator
	return srv, func(method, url string, body any) (int, string, any) {
		return doJSON(t, mux, method, url, body)
	}
}

// seedTeamTask 建团队任务并推进到指定状态（conv 手工绑定——与 ensureTaskConversation 团队分支同形态）。
func seedTeamTask(t *testing.T, srv *Server, engID, projID, agentID string) (*store.Task, *store.Conversation) {
	t.Helper()
	task, err := srv.Store.CreateTask(&store.Task{
		EngineeringID: engID, Title: "回喂任务", AssigneeType: store.AssigneeProject, AssigneeID: projID,
	})
	if err != nil {
		t.Fatal(err)
	}
	conv, err := srv.Store.CreateConversation(&store.Conversation{Scope: "project", ProjectID: &projID, Title: task.Title})
	if err != nil {
		t.Fatal(err)
	}
	if _, bound, err := srv.Store.BindTaskConversation(task.ID, conv.ID); err != nil || !bound {
		t.Fatalf("绑定失败: bound=%v err=%v", bound, err)
	}
	if _, _, err := srv.Store.ApplyTaskEvent(task.ID, store.TaskEvent{Kind: store.EvStart}, store.ActorUser, "rw"); err != nil {
		t.Fatal(err)
	}
	return task, conv
}

func TestTaskWakeRules(t *testing.T) {
	srv, _ := wakeFixture(t)
	agent, _ := srv.Store.CreateAgent(&store.Agent{Name: "协调者"})
	eng, _ := srv.Store.CreateEngineering(&store.Engineering{Name: "工程", DefaultAgentID: agent.ID})
	proj, _ := srv.Store.CreateProject(&store.Project{Name: "团队"})

	// 存量项目会话（未绑任务）：回调静默返回，零行为
	plain, _ := srv.Store.CreateConversation(&store.Conversation{Scope: "project", ProjectID: &proj.ID, Title: "存量"})
	srv.wakeTaskCoordinator(plain.ID) // 不 panic 即过

	// 规则 1：父会话仍有 running 委派 → 不动
	task, conv := seedTeamTask(t, srv, eng.ID, proj.ID, agent.ID)
	if err := srv.Store.CreateDelegate(&store.Delegate{ID: "dlg-rule1", ParentConversationID: conv.ID,
		ChildConversationID: "child-x", MemberAgentID: agent.ID, Status: "running"}); err != nil {
		t.Fatal(err)
	}
	srv.wakeTaskCoordinator(conv.ID)
	got, _ := srv.Store.GetTask(task.ID)
	if got.Status != store.TaskInProgress || got.WakeCount != 0 {
		t.Fatalf("规则 1：running 委派应不回喂: %+v", got)
	}

	// 规则 3：wake_count 达上限 → waiting+failed（EvWakeLimit），且不再发起运行
	//（先把规则 1 的委派置终态——「全部到终态」是回喂触发的既有前提）
	if err := srv.Store.UpdateDelegateStatus("dlg-rule1", "stopped", "", "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.Store.DB.Exec(`UPDATE task SET wake_count=5 WHERE id=?`, task.ID); err != nil {
		t.Fatal(err)
	}
	srv.wakeTaskCoordinator(conv.ID)
	got, _ = srv.Store.GetTask(task.ID)
	if got.Status != store.TaskWaiting || got.WaitingKind != store.WaitFailed {
		t.Fatalf("规则 3：达上限应等你·失败: %+v", got)
	}
	logs, _ := srv.Store.ListTaskStatusLogs(task.ID)
	if logs[len(logs)-1].Reason != "wake_limit" {
		t.Fatalf("状态记录应 wake_limit: %+v", logs[len(logs)-1])
	}

	// 规则 4：正常回喂——计数 +1 并发起协调者运行（无模型→装配失败→run.error 补记→等你·失败）
	task2, conv2 := seedTeamTask(t, srv, eng.ID, proj.ID, agent.ID)
	srv.wakeTaskCoordinator(conv2.ID)
	deadline := time.Now().Add(5 * time.Second)
	var got2 *store.Task
	for {
		got2, _ = srv.Store.GetTask(task2.ID)
		if got2.Status == store.TaskWaiting && got2.WaitingKind == store.WaitFailed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("规则 4：回喂运行应使任务回执失败（超时）: %+v", got2)
		}
		time.Sleep(50 * time.Millisecond)
	}
	// 规则隔离：规则 3 的任务（早已 waiting+failed、count=5）不被规则 4 的回喂触碰
	got, _ = srv.Store.GetTask(task.ID)
	if got.Status != store.TaskWaiting || got.WaitingKind != store.WaitFailed || got.WakeCount != 5 {
		t.Fatalf("规则隔离失真（另一任务被动）: %+v", got)
	}
	if got2, _ := srv.Store.GetTask(task2.ID); got2.WakeCount != 1 {
		t.Fatalf("规则 4：回喂计数应 +1: %d", got2.WakeCount)
	}

	// 回喂后再喂：任务已 waiting+failed（非 in_progress）→ 规则闸静默，计数不再增长
	srv.wakeTaskCoordinator(conv2.ID)
	if got2, _ := srv.Store.GetTask(task2.ID); got2.WakeCount != 1 {
		t.Fatalf("非进行中任务不应再回喂: %d", got2.WakeCount)
	}
}

// TestStopAllForParent 取消/停止任务连带停运行中委派（REQ-640-e9c6）。
func TestStopAllForParent(t *testing.T) {
	srv, _ := wakeFixture(t)
	stopped := make(chan string, 2)
	srv.Delegates.StopRun = func(convID string) bool { stopped <- convID; return true }
	proj, _ := srv.Store.CreateProject(&store.Project{Name: "团队"})
	parent, err := srv.Store.CreateConversation(&store.Conversation{Scope: "project", ProjectID: &proj.ID, Title: "p"})
	if err != nil {
		t.Fatal(err)
	}
	ag, _ := srv.Store.CreateAgent(&store.Agent{Name: "成员"})
	child, err := srv.Store.CreateConversation(&store.Conversation{Scope: "agent", AgentID: &ag.ID, Title: "c"})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Store.CreateDelegate(&store.Delegate{ParentConversationID: parent.ID,
		ChildConversationID: child.ID, Status: "running"}); err != nil {
		t.Fatal(err)
	}
	if n := srv.Delegates.StopAllForParent(parent.ID); n != 1 {
		t.Fatalf("应停 1 个委派: %d", n)
	}
	select {
	case got := <-stopped:
		if got != child.ID {
			t.Fatalf("应停子会话运行: %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("StopRun 未被调")
	}
	var stoppedRow *store.Delegate
	if ds, _ := srv.Store.ListDelegatesByParent(parent.ID); len(ds) > 0 {
		stoppedRow = ds[0]
	}
	if stoppedRow == nil || stoppedRow.Status != "stopped" {
		t.Fatalf("委派应落 stopped: %+v", stoppedRow)
	}
}
