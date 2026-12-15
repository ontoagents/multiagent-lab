package tool

// REQ-668-79d0/M478-79d0 todo_write 生命周期单测：cancelled 终态 / 空数组清空 / mode 校验、
// patch 合并保序（原实现把变更项排到最前）、按轮封存（新用户轮不继承上一轮清单；续跑与
// 归属未知沿存量继承口径）。

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	einotool "github.com/cloudwego/eino/components/tool"

	"github.com/ontoagents/ontoagents/backend/internal/store"
)

type todoFixture668 struct {
	st  *store.Store
	ag  *store.Agent
	conv *store.Conversation
}

func newTodoFixture668(t *testing.T) *todoFixture668 {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ag, err := st.CreateAgent(&store.Agent{Name: "todoer"})
	if err != nil {
		t.Fatal(err)
	}
	conv, err := st.CreateConversation(&store.Conversation{Scope: "agent", AgentID: &ag.ID, Title: "todo"})
	if err != nil {
		t.Fatal(err)
	}
	return &todoFixture668{st: st, ag: ag, conv: conv}
}

func (f *todoFixture668) tool(t *testing.T, runID string, inherit bool) einotool.InvokableTool {
	t.Helper()
	bt, err := NewTodoWriteTool(TodoDeps{Store: f.st, ConversationID: f.conv.ID, RunID: runID, InheritPrev: inherit})
	if err != nil {
		t.Fatal(err)
	}
	it, ok := bt.(einotool.InvokableTool)
	if !ok {
		t.Fatal("todo_write 应为 InvokableTool")
	}
	return it
}

func todoInvoke668(t *testing.T, it einotool.InvokableTool, args string) todoWriteOut {
	t.Helper()
	out, err := it.InvokableRun(context.Background(), args)
	if err != nil {
		t.Fatalf("invoke %s: %v", args, err)
	}
	var res todoWriteOut
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("回执非法 JSON: %s", out)
	}
	return res
}

func (f *todoFixture668) stored(t *testing.T) (*store.Conversation, []TodoItem) {
	t.Helper()
	conv, err := f.st.GetConversation(f.conv.ID)
	if err != nil {
		t.Fatal(err)
	}
	return conv, ParseTodoItems(conv.TodoJSON)
}

func titlesOf(items []TodoItem) string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.Title+":"+it.Status)
	}
	return strings.Join(out, " | ")
}

// TestTodoWriteCancelledAndClear：cancelled 是合规终态（回执 [-]）；full 传空数组清空；
// patch 传空拒绝；未知 mode 拒绝且清单不变；非法状态仍拒绝。
func TestTodoWriteCancelledAndClear(t *testing.T) {
	f := newTodoFixture668(t)
	it := f.tool(t, "runA", false)
	res := todoInvoke668(t, it, `{"todos":[{"title":"设计","status":"done"},{"title":"文档","status":"cancelled"},{"title":"实现","status":"in_progress"}]}`)
	if res.Error != "" || res.Count != 3 || !strings.Contains(res.Receipt, "[-] 文档") || !strings.Contains(res.Receipt, "[~] 实现") {
		t.Fatalf("cancelled 应为合规终态: %+v", res)
	}
	conv, _ := f.stored(t)
	if conv.TodoRunID != "runA" {
		t.Fatalf("写入应记归属运行: %q", conv.TodoRunID)
	}
	// patch 空拒绝
	if res := todoInvoke668(t, it, `{"mode":"patch","todos":[]}`); res.Error == "" || !strings.Contains(res.Error, "不能为空") {
		t.Fatalf("patch 空应拒绝: %+v", res)
	}
	// 未知 mode 拒绝且不改清单（原实现按 full 覆写——拼错 mode 会静默丢项）
	if res := todoInvoke668(t, it, `{"mode":"merge","todos":[{"title":"x","status":"done"}]}`); res.Error == "" || !strings.Contains(res.Error, "mode 非法") {
		t.Fatalf("未知 mode 应拒绝: %+v", res)
	}
	if _, items := f.stored(t); len(items) != 3 {
		t.Fatalf("被拒写入不应改清单: %s", titlesOf(items))
	}
	// 非法状态拒绝
	if res := todoInvoke668(t, it, `{"todos":[{"title":"x","status":"skipped"}]}`); res.Error == "" {
		t.Fatalf("非法状态应拒绝: %+v", res)
	}
	// full 传空数组=清空
	res = todoInvoke668(t, it, `{"todos":[]}`)
	if res.Error != "" || res.Count != 0 || !strings.Contains(res.Receipt, "清单已清空") {
		t.Fatalf("空数组应清空清单: %+v", res)
	}
	conv, items := f.stored(t)
	if conv.TodoJSON != "" || len(items) != 0 || len(ParseTodoItems(conv.TodoJSON)) != 0 {
		t.Fatalf("清空后不应有清单: %q", conv.TodoJSON)
	}
}

// TestTodoWritePatchKeepsOrder：基线项原位更新、新项追加在末尾（治「每更新一次清单自己换序」）。
func TestTodoWritePatchKeepsOrder(t *testing.T) {
	f := newTodoFixture668(t)
	it := f.tool(t, "runA", false)
	todoInvoke668(t, it, `{"todos":[{"title":"设计","status":"done"},{"title":"实现","status":"in_progress"},{"title":"测试","status":"pending"}]}`)
	res := todoInvoke668(t, it, `{"mode":"patch","todos":[{"title":"实现","status":"done"},{"title":"评审","status":"pending"}]}`)
	if res.Error != "" || res.SealedPrev {
		t.Fatalf("同一运行内 patch 应继承: %+v", res)
	}
	_, items := f.stored(t)
	if got := titlesOf(items); got != "设计:done | 实现:done | 测试:pending | 评审:pending" {
		t.Fatalf("patch 应保持基线顺序、新项追加: %s", got)
	}
	if strings.Join(res.Todos, "\n") != "[x] 设计\n[x] 实现\n[ ] 测试\n[ ] 评审" {
		t.Fatalf("回执顺序应与存储一致: %q", res.Todos)
	}
}

// TestTodoWriteSealByRun：新用户轮（InheritPrev=false）不继承非本次运行写的清单；同轮后续写入、
// 续跑语义、归属未知沿继承口径；迁移前写的清单（归属空串）在新用户轮按封存处理。
func TestTodoWriteSealByRun(t *testing.T) {
	f := newTodoFixture668(t)
	// runA：建三项清单
	todoInvoke668(t, f.tool(t, "runA", false), `{"todos":[{"title":"设计","status":"done"},{"title":"实现","status":"in_progress"},{"title":"测试","status":"pending"}]}`)
	// runB（新用户轮）：patch 只带一项——上一轮清单封存，不得继承
	res := todoInvoke668(t, f.tool(t, "runB", false), `{"mode":"patch","todos":[{"title":"新任务项","status":"pending"}]}`)
	if res.Error != "" || !res.SealedPrev || res.Count != 1 || !strings.Contains(res.Receipt, "已封存") {
		t.Fatalf("新用户轮应封存上一轮清单: %+v", res)
	}
	conv, items := f.stored(t)
	if conv.TodoRunID != "runB" || titlesOf(items) != "新任务项:pending" {
		t.Fatalf("封存后清单应只有本轮项、归属改写: run=%s items=%s", conv.TodoRunID, titlesOf(items))
	}
	// runB 同轮后续写入：继承本轮清单
	res = todoInvoke668(t, f.tool(t, "runB", false), `{"mode":"patch","todos":[{"title":"新任务项","status":"done"},{"title":"第二步","status":"in_progress"}]}`)
	if res.Error != "" || res.SealedPrev {
		t.Fatalf("同一运行后续 patch 不应封存: %+v", res)
	}
	if _, items := f.stored(t); titlesOf(items) != "新任务项:done | 第二步:in_progress" {
		t.Fatalf("同轮 patch 应继承: %s", titlesOf(items))
	}
	// runC 续跑语义：沿用现有清单
	res = todoInvoke668(t, f.tool(t, "runC", true), `{"mode":"patch","todos":[{"title":"续跑项","status":"pending"}]}`)
	if res.Error != "" || res.SealedPrev {
		t.Fatalf("续跑不应封存: %+v", res)
	}
	if _, items := f.stored(t); titlesOf(items) != "新任务项:done | 第二步:in_progress | 续跑项:pending" {
		t.Fatalf("续跑应沿用清单: %s", titlesOf(items))
	}
	// 归属未知（RunID 空，非运行期）：沿封存前口径恒继承
	res = todoInvoke668(t, f.tool(t, "", false), `{"mode":"patch","todos":[{"title":"未知项","status":"pending"}]}`)
	if res.Error != "" || res.SealedPrev || res.Count != 4 {
		t.Fatalf("归属未知应继承: %+v", res)
	}
	// 迁移前写的清单（归属空串）：新用户轮按封存处理
	conv2, err := f.st.CreateConversation(&store.Conversation{Scope: "agent", AgentID: &f.ag.ID, Title: "legacy"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.st.SaveConversationTodo(conv2.ID, `[{"title":"旧待办","status":"pending"}]`); err != nil {
		t.Fatal(err)
	}
	bt, _ := NewTodoWriteTool(TodoDeps{Store: f.st, ConversationID: conv2.ID, RunID: "runD"})
	res = todoInvoke668(t, bt.(einotool.InvokableTool), `{"mode":"patch","todos":[{"title":"本轮项","status":"pending"}]}`)
	if !res.SealedPrev || res.Count != 1 {
		t.Fatalf("归属未知的存量清单在新用户轮应封存: %+v", res)
	}
	got, _ := f.st.GetConversation(conv2.ID)
	if got.TodoRunID != "runD" || titlesOf(ParseTodoItems(got.TodoJSON)) != "本轮项:pending" {
		t.Fatalf("封存写入失真: %+v", got)
	}
}
