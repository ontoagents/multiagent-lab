package chat

// REQ-668-79d0/M478-79d0 任务清单生命周期端到端（真实装配＋SQLite＋Run 公共路径，桩模型沿
// taskrun_test 形态）：
//   ① 新用户轮写清单→归属本次运行；系统提示词带 v3 收尾纪律；
//   ② 下一用户轮：请求尾部回注「上一轮未收尾事项」（只列未收尾项）、patch 不继承上一轮清单（封存）；
//   ③ 续跑语义（tool.WithTodoInherit）：回注清单全文、patch 沿用；
//   ④ 任务交付卡兜底 unfinished 只读本次运行写的清单（更早运行的遗留项不进卡）。

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ontoagents/ontoagents/backend/internal/store"
	"github.com/ontoagents/ontoagents/backend/internal/tool"
)

func todoCall668(id, args string) []map[string]any {
	return []map[string]any{{"index": 0, "id": id, "type": "function",
		"function": map[string]any{"name": "todo_write", "arguments": args}}}
}

func (f *fakeChatServer) body668(t *testing.T, i int) fakeChatRequest {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if i >= len(f.bodies) {
		t.Fatalf("桩模型第 %d 次请求未到达（共 %d）", i+1, len(f.bodies))
	}
	return f.bodies[i]
}

func TestTodoLifecycleSealAndNote(t *testing.T) {
	f := newTaskRunFixture(t)
	fake := newFakeChatServer(t)
	var call int
	fake.respond = func(fakeChatRequest) fakeReply {
		fake.mu.Lock()
		call++
		n := call
		fake.mu.Unlock()
		switch n {
		case 1: // run1：建清单
			return fakeReply{toolCalls: todoCall668("c1", `{"todos":[{"title":"设计","status":"done"},{"title":"实现","status":"in_progress"},{"title":"测试","status":"pending"}]}`)}
		case 3: // run2：新用户轮 patch——上一轮清单已封存
			return fakeReply{toolCalls: todoCall668("c3", `{"mode":"patch","todos":[{"title":"新任务项","status":"pending"}]}`)}
		case 5: // run3：续跑语义 patch——沿用
			return fakeReply{toolCalls: todoCall668("c5", `{"mode":"patch","todos":[{"title":"新任务项","status":"done"}]}`)}
		}
		return fakeReply{content: "收工。"}
	}
	ag := f.agent(t, fake, "")
	conv, err := f.st.CreateConversation(&store.Conversation{Scope: "agent", AgentID: &ag.ID, Title: "清单"})
	if err != nil {
		t.Fatal(err)
	}

	// ① run1
	if res := runTaskAt(t, f, conv, ag, "run1", "做第一件事"); res.Error != "" {
		t.Fatalf("run1 不应失败: %+v", res)
	}
	c, _ := f.st.GetConversation(conv.ID)
	if c.TodoRunID != "run1" || len(tool.ParseTodoItems(c.TodoJSON)) != 3 {
		t.Fatalf("run1 清单应归属本次运行: run=%q json=%s", c.TodoRunID, c.TodoJSON)
	}
	if sys := fake.body668(t, 0).text("system"); !strings.Contains(sys, "结束回复前把清单收尾") {
		t.Fatalf("基础提示词 v3 应带清单收尾纪律: %.200s", sys)
	}
	if sys := fake.body668(t, 0).text("system"); strings.Contains(sys, "任务清单里未收尾") || strings.Contains(sys, "本次任务的任务清单") {
		t.Fatalf("无清单时不应回注: %.200s", sys)
	}

	// ② run2：新用户轮
	conv, _ = f.st.GetConversation(conv.ID)
	if res := runTaskAt(t, f, conv, ag, "run2", "做第二件事"); res.Error != "" {
		t.Fatalf("run2 不应失败: %+v", res)
	}
	c, _ = f.st.GetConversation(conv.ID)
	items := tool.ParseTodoItems(c.TodoJSON)
	if c.TodoRunID != "run2" || len(items) != 1 || items[0].Title != "新任务项" {
		t.Fatalf("新用户轮不应继承上一轮清单: run=%q items=%+v", c.TodoRunID, items)
	}
	sys2 := fake.body668(t, 2).text("system")
	if !strings.Contains(sys2, "上一轮任务清单里未收尾的事项") || !strings.Contains(sys2, "· 实现") || !strings.Contains(sys2, "· 测试") {
		t.Fatalf("新用户轮应回注上一轮未收尾事项: %.300s", sys2)
	}
	if strings.Contains(sys2, "· 设计") {
		t.Fatalf("已完成项不应出现在未收尾回注: %.300s", sys2)
	}

	// ③ run3：续跑语义
	conv, _ = f.st.GetConversation(conv.ID)
	ctx, cancel := context.WithTimeout(tool.WithTodoInherit(context.Background()), 30*time.Second)
	defer cancel()
	if res, err := f.s.Run(ctx, conv, ag, "run3", "继续", 0, false, nil); err != nil || res.Error != "" {
		t.Fatalf("run3 不应失败: res=%+v err=%v", res, err)
	}
	sys3 := fake.body668(t, 4).text("system")
	if !strings.Contains(sys3, "本次任务的任务清单") || !strings.Contains(sys3, "[ ] 新任务项") {
		t.Fatalf("续跑应回注清单全文: %.300s", sys3)
	}
	c, _ = f.st.GetConversation(conv.ID)
	items = tool.ParseTodoItems(c.TodoJSON)
	if c.TodoRunID != "run3" || len(items) != 1 || items[0].Status != "done" {
		t.Fatalf("续跑应沿用清单: run=%q items=%+v", c.TodoRunID, items)
	}
}

// TestTodoContextNoteClosedAndCap：上一轮清单已全部收尾→新用户轮不回注；未收尾项超上限截断标注。
func TestTodoContextNoteClosedAndCap(t *testing.T) {
	f := newTaskRunFixture(t)
	ag, err := f.st.CreateAgent(&store.Agent{Name: "note"})
	if err != nil {
		t.Fatal(err)
	}
	conv, err := f.st.CreateConversation(&store.Conversation{Scope: "agent", AgentID: &ag.ID, Title: "note"})
	if err != nil {
		t.Fatal(err)
	}
	note := func(runID string, inherit bool) string {
		ctx := tool.WithTodoRun(context.Background(), tool.TodoRunInfo{RunID: runID, Inherit: inherit})
		return f.s.todoContextNote(ctx, conv)
	}
	if got := note("runB", false); got != "" {
		t.Fatalf("无清单不应回注: %q", got)
	}
	if err := f.st.SaveConversationTodoRun(conv.ID, `[{"title":"设计","status":"done"},{"title":"文档","status":"cancelled"}]`, "runA"); err != nil {
		t.Fatal(err)
	}
	if got := note("runB", false); got != "" {
		t.Fatalf("已全部收尾的上一轮清单不应回注: %q", got)
	}
	if got := note("runB", true); !strings.Contains(got, "[x] 设计") || !strings.Contains(got, "[-] 文档") {
		t.Fatalf("续跑应回注全文（含终态标记）: %q", got)
	}
	if got := note("runA", false); !strings.Contains(got, "本次任务的任务清单") {
		t.Fatalf("清单为本次运行所写应按当前清单回注: %q", got)
	}
	var b strings.Builder
	b.WriteString("[")
	for i := 0; i < 12; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"title":"待办%d","status":"pending"}`, i)
	}
	b.WriteString("]")
	if err := f.st.SaveConversationTodoRun(conv.ID, b.String(), "runA"); err != nil {
		t.Fatal(err)
	}
	got := note("runB", false)
	if strings.Count(got, "· ") != todoNoteOpenCap || !strings.Contains(got, fmt.Sprintf("另有 %d 项", 12-todoNoteOpenCap)) {
		t.Fatalf("未收尾项应截断到 %d 项并标注: %q", todoNoteOpenCap, got)
	}
	if f.s.todoContextNote(context.Background(), conv) != "" {
		t.Fatal("非运行期（ctx 无归属）不应回注")
	}
}

// TestDeliverableFallbackReadsOwnRunTodo：交付卡兜底 unfinished 只读本次运行写的清单。
func TestDeliverableFallbackReadsOwnRunTodo(t *testing.T) {
	f := newTaskRunFixture(t)
	fake := newFakeChatServer(t)
	var call int
	fake.respond = func(fakeChatRequest) fakeReply {
		fake.mu.Lock()
		call++
		n := call
		fake.mu.Unlock()
		if n == 2 { // r2 首步：写一张带未收尾项的清单
			return fakeReply{toolCalls: todoCall668("d2", `{"todos":[{"title":"本轮待办","status":"pending"}]}`)}
		}
		return fakeReply{content: "做完了，直接看上面。"}
	}
	ag := f.agent(t, fake, "")
	task, conv := f.task(t, ag, store.ConfirmManual, "")
	// 预置一张属于更早运行（r0）的清单——不得进入 r1 的交付卡
	if err := f.st.SaveConversationTodoRun(conv.ID, `[{"title":"陈旧待办","status":"pending"}]`, "r0"); err != nil {
		t.Fatal(err)
	}
	if res := runTask(t, f.s, conv, ag, "r1"); res.Error != "" {
		t.Fatalf("r1 不应失败: %+v", res)
	}
	got, _ := f.st.GetTask(task.ID)
	var d Deliverable
	if err := json.Unmarshal(got.Deliverable, &d); err != nil {
		t.Fatal(err)
	}
	if d.Structured || len(d.Unfinished) != 0 {
		t.Fatalf("更早运行的清单不应进入本轮交付卡: %+v", d)
	}
	conv2, _ := f.st.GetConversation(conv.ID)
	if res := runTaskAt(t, f, conv2, ag, "r2", "打回重写"); res.Error != "" {
		t.Fatalf("r2 不应失败: %+v", res)
	}
	got, _ = f.st.GetTask(task.ID)
	if err := json.Unmarshal(got.Deliverable, &d); err != nil {
		t.Fatal(err)
	}
	if d.Structured || d.RunID != "r2" || len(d.Unfinished) != 1 || d.Unfinished[0] != "本轮待办" {
		t.Fatalf("交付卡兜底应只带本轮清单的未收尾项: %+v", d)
	}
}
