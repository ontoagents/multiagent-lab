package chat

// REQ-637-6740/M445-6740 任务运行联动端到端单测（124 号 §8 T2 清单：四类终态→状态、非任务会话零变化、
// 目录解析优先级、简报段进入指令透镜）。走真实装配＋SQLite 检查点＋Run/Resume 公共路径，只把远端
// 模型换成 OpenAI 兼容桩（沿 interrupt_anchor_test 形态）——观察器用生产实现 TaskRunObserver。

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ontoagents/ontoagents/backend/internal/fsutil"
	"github.com/ontoagents/ontoagents/backend/internal/secrets"
	"github.com/ontoagents/ontoagents/backend/internal/store"
	"github.com/ontoagents/ontoagents/backend/internal/tool"
)

// ---- OpenAI 兼容桩模型服务 ----

type fakeMsg struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	ToolCallID string          `json:"tool_call_id"`
}

type fakeChatRequest struct {
	Stream   bool      `json:"stream"`
	Messages []fakeMsg `json:"messages"`
}

type fakeReply struct {
	content   string
	toolCalls []map[string]any
}

func (r fakeChatRequest) text(role string) string {
	var b strings.Builder
	for _, m := range r.Messages {
		if m.Role != role {
			continue
		}
		var s string
		if json.Unmarshal(m.Content, &s) == nil {
			b.WriteString(s + "\n")
		} else {
			b.WriteString(string(m.Content) + "\n")
		}
	}
	return b.String()
}

// fakeChatServer 可编程应答的桩模型服务：记录每个请求体（断言系统提示词），respond 决定回复；
// status 非 0 直接回该状态码（失败场景）；hold 非空时请求阻塞到 hold 关闭或客户端断开（活跃运行）。
type fakeChatServer struct {
	*httptest.Server
	mu      sync.Mutex
	bodies  []fakeChatRequest
	respond func(fakeChatRequest) fakeReply
	status  int
	hold    chan struct{}
	entered chan struct{}
}

func newFakeChatServer(t *testing.T) *fakeChatServer {
	t.Helper()
	f := &fakeChatServer{entered: make(chan struct{}, 64)}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req fakeChatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.bodies = append(f.bodies, req)
		respond, status, hold := f.respond, f.status, f.hold
		f.mu.Unlock()
		f.entered <- struct{}{}
		if status != 0 {
			http.Error(w, "stub model failure", status)
			return
		}
		if hold != nil {
			select {
			case <-hold:
			case <-r.Context().Done():
				return
			}
		}
		message := map[string]any{"role": "assistant", "content": "done"}
		finish := "stop"
		if respond != nil {
			rep := respond(req)
			message["content"] = rep.content
			if len(rep.toolCalls) > 0 {
				message["content"] = ""
				message["tool_calls"] = rep.toolCalls
				finish = "tool_calls"
			}
		}
		field := "message"
		if req.Stream {
			field = "delta"
			w.Header().Set("Content-Type", "text/event-stream")
		}
		b, _ := json.Marshal(map[string]any{"id": "fixture", "object": "chat.completion", "model": "fixture",
			"choices": []map[string]any{{"index": 0, field: message, "finish_reason": finish}}})
		if req.Stream {
			fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", b)
		} else {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(b)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeChatServer) systemPrompts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.bodies))
	for _, b := range f.bodies {
		out = append(out, b.text("system"))
	}
	return out
}

func toolCallStub(name string) []map[string]any {
	return []map[string]any{{"index": 0, "id": "call_" + name, "type": "function",
		"function": map[string]any{"name": name, "arguments": "{}"}}}
}

// ---- 夹具 ----

type taskRunFixture struct {
	st  *store.Store
	s   *Service
	eng *store.Engineering
	obs *TaskRunObserver
}

func newTaskRunFixture(t *testing.T) *taskRunFixture {
	t.Helper()
	oldStreaming := turnLoopStreamingDefault
	turnLoopStreamingDefault = false
	t.Cleanup(func() { turnLoopStreamingDefault = oldStreaming })
	dir := t.TempDir()
	box, err := secrets.LoadKeyFile(filepath.Join(dir, ".secret"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	eng, err := st.CreateEngineering(&store.Engineering{Name: "任务工程"})
	if err != nil {
		t.Fatal(err)
	}
	reg := tool.NewRegistry()
	if err := tool.RegisterBuiltin(reg); err != nil {
		t.Fatal(err)
	}
	s := NewService(st, &Assembler{Store: st, Box: box, Tools: reg, CheckPoints: NewStoreCheckPointStore(st)}, nil)
	obs := NewTaskRunObserver(st)
	s.RunObservers = append(s.RunObservers, obs)
	return &taskRunFixture{st: st, s: s, eng: eng, obs: obs}
}

func (f *taskRunFixture) agent(t *testing.T, fake *fakeChatServer, approval string) *store.Agent {
	t.Helper()
	conn, err := f.st.CreateConnection(&store.ModelConnection{Name: "fixture-conn-" + fake.URL[len(fake.URL)-6:], ConnType: "chat", Protocol: "openai_compat",
		BaseURL: fake.URL, ModelName: "fixture", Enabled: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ag, err := f.st.CreateAgent(&store.Agent{Name: "执行者-" + conn.ID[:6], ModelConnID: &conn.ID, Tools: []string{"current_time"}, ToolApproval: approval, MaxIteration: 10})
	if err != nil {
		t.Fatal(err)
	}
	return ag
}

// task 建任务并绑定执行会话（同 api.launchTask 的绑定形态：scope=agent＋任务所属工程）。
func (f *taskRunFixture) task(t *testing.T, ag *store.Agent, confirmMode, workDir string) (*store.Task, *store.Conversation) {
	t.Helper()
	task, err := f.st.CreateTask(&store.Task{EngineeringID: f.eng.ID, Title: "整理周报", Description: "汇总本周进展",
		Acceptance: []string{"有数据", "不超过一页"}, AssigneeID: ag.ID, ConfirmMode: confirmMode, WorkDir: workDir})
	if err != nil {
		t.Fatal(err)
	}
	conv, err := f.st.CreateConversation(&store.Conversation{Scope: "agent", AgentID: &ag.ID, EngineeringID: &f.eng.ID, Title: task.Title})
	if err != nil {
		t.Fatal(err)
	}
	if _, bound, err := f.st.BindTaskConversation(task.ID, conv.ID); err != nil || !bound {
		t.Fatalf("绑定失败: bound=%v err=%v", bound, err)
	}
	// 绑定前的对象不带 task_id：重读（生产入口 ensureTaskConversation 同此）
	conv, err = f.st.GetConversation(conv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if conv.TaskID == nil || *conv.TaskID != task.ID {
		t.Fatalf("绑定会话应带反向指针: %+v", conv.TaskID)
	}
	return task, conv
}

type taskState struct {
	status, kind string
	logs         []*store.TaskStatusLog
}

func (f *taskRunFixture) state(t *testing.T, taskID string) taskState {
	t.Helper()
	got, err := f.st.GetTask(taskID)
	if err != nil {
		t.Fatal(err)
	}
	logs, err := f.st.ListTaskStatusLogs(taskID)
	if err != nil {
		t.Fatal(err)
	}
	return taskState{status: got.Status, kind: got.WaitingKind, logs: logs}
}

// rows 状态记录摘要行：from>to[kind]/reason/actor/run。
func (st taskState) rows() []string {
	out := make([]string, 0, len(st.logs))
	for _, l := range st.logs {
		out = append(out, fmt.Sprintf("%s>%s[%s]/%s/%s/%s", l.FromStatus, l.ToStatus, l.WaitingKind, l.Reason, l.Actor, l.RunID))
	}
	return out
}

func runTask(t *testing.T, s *Service, conv *store.Conversation, ag *store.Agent, runID string) *RunResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, err := s.Run(ctx, conv, ag, runID, "开始", 0, false, nil)
	if err != nil {
		t.Fatalf("run %s: %v", runID, err)
	}
	return res
}

// TestTaskRunObserverCompleted 完成终态：人工确认任务→等你·待确认交付；自动确认任务→已完成；
// 简报段与任务工作目录进入系统提示词；状态记录两行（用户启动＋系统终态，带 run_id）。
func TestTaskRunObserverCompleted(t *testing.T) {
	f := newTaskRunFixture(t)
	fake := newFakeChatServer(t)
	ag := f.agent(t, fake, "")
	workDir := filepath.Join(t.TempDir(), "task-dir")
	task, conv := f.task(t, ag, store.ConfirmManual, workDir)
	if _, _, err := f.st.ApplyTaskEvent(task.ID, store.TaskEvent{Kind: store.EvStart}, store.ActorUser, "r1"); err != nil {
		t.Fatal(err)
	}
	if res := runTask(t, f.s, conv, ag, "r1"); res.Error != "" {
		t.Fatalf("运行不应失败: %+v", res)
	}
	got := f.state(t, task.ID)
	if got.status != store.TaskWaiting || got.kind != store.WaitDeliverable {
		t.Fatalf("人工确认任务完成后应等你·待确认交付: %s/%s", got.status, got.kind)
	}
	want := []string{
		"todo>in_progress[]/started/user/r1",
		"in_progress>waiting[deliverable]/completed/system/r1",
	}
	if rows := got.rows(); strings.Join(rows, "|") != strings.Join(want, "|") {
		t.Fatalf("状态记录失真:\n got %v\nwant %v", rows, want)
	}

	// 简报段与任务工作目录进入系统提示词（真实装配链）
	prompts := fake.systemPrompts()
	if len(prompts) == 0 {
		t.Fatal("桩模型未收到请求")
	}
	sys := prompts[len(prompts)-1]
	for _, want := range []string{"# 当前任务", "标题：整理周报", "目标：汇总本周进展", "验收标准：", "1. 有数据", "2. 不超过一页", "<deliverable>", "# 任务工作目录", fsutil.NormalizeDir(workDir)} {
		if !strings.Contains(sys, want) {
			t.Fatalf("系统提示词缺 %q:\n%s", want, sys)
		}
	}
	// 非任务会话的提示词不含简报段
	plain, _ := f.st.CreateConversation(&store.Conversation{Scope: "agent", AgentID: &ag.ID, Title: "直聊"})
	if res := runTask(t, f.s, plain, ag, "p1"); res.Error != "" {
		t.Fatalf("直聊运行不应失败: %+v", res)
	}
	if p := fake.systemPrompts(); strings.Contains(p[len(p)-1], "# 当前任务") {
		t.Fatalf("非任务会话不应注入任务简报段")
	}
	// 非任务会话运行：任务状态零变化
	if after := f.state(t, task.ID); after.status != got.status || len(after.logs) != len(got.logs) {
		t.Fatalf("非任务会话运行不应改动任务: %s rows=%v", after.status, after.rows())
	}

	// 自动确认任务：完成即已完成
	auto, aconv := f.task(t, ag, store.ConfirmAuto, "")
	if res := runTask(t, f.s, aconv, ag, "a1"); res.Error != "" {
		t.Fatalf("自动确认任务运行不应失败: %+v", res)
	}
	if got := f.state(t, auto.ID); got.status != store.TaskDone {
		t.Fatalf("自动确认任务完成后应已完成: %s/%s", got.status, got.kind)
	}
}

// TestTaskRunObserverInterrupted 挂起终态按子类细分：工具审批挂起→等你·等审批；答复恢复→进行中；
// 收束→等你·待确认交付。
func TestTaskRunObserverInterrupted(t *testing.T) {
	f := newTaskRunFixture(t)
	fake := newFakeChatServer(t)
	var call int
	fake.respond = func(req fakeChatRequest) fakeReply {
		fake.mu.Lock()
		call++
		n := call
		fake.mu.Unlock()
		if n == 1 {
			return fakeReply{toolCalls: toolCallStub("current_time")}
		}
		return fakeReply{content: "审批后完成"}
	}
	ag := f.agent(t, fake, "all")
	task, conv := f.task(t, ag, store.ConfirmManual, "")
	if res := runTask(t, f.s, conv, ag, "r1"); res.Error != "" {
		t.Fatalf("首轮不应报错（挂起非失败）: %+v", res)
	}
	got := f.state(t, task.ID)
	if got.status != store.TaskWaiting || got.kind != store.WaitApproval {
		t.Fatalf("审批挂起应等你·等审批: %s/%s", got.status, got.kind)
	}
	// 答复恢复（Resume）：run.started → 进行中；收束 → 待确认交付
	conv, err := f.st.GetConversation(conv.ID)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := f.s.Resume(ctx, conv, ag, "r2", tool.ApprovalApprove, 0, false, nil); err != nil {
		t.Fatal(err)
	}
	got = f.state(t, task.ID)
	if got.status != store.TaskWaiting || got.kind != store.WaitDeliverable {
		t.Fatalf("恢复收束后应等你·待确认交付: %s/%s", got.status, got.kind)
	}
	want := []string{
		"todo>in_progress[]/run_started/system/r1", // 未经启动直接运行：run.started 把待开始转进行中
		"in_progress>waiting[approval]/interrupted/system/r1",
		"waiting>in_progress[]/run_started/system/r2",
		"in_progress>waiting[deliverable]/completed/system/r2",
	}
	if rows := got.rows(); strings.Join(rows, "|") != strings.Join(want, "|") {
		t.Fatalf("状态记录失真:\n got %v\nwant %v", rows, want)
	}
}

// TestTaskRunObserverErrorAndStopped 运行失败→等你·失败；停止→待开始（停止后可重新启动）。
func TestTaskRunObserverErrorAndStopped(t *testing.T) {
	f := newTaskRunFixture(t)
	// 失败：桩模型回 500
	fake := newFakeChatServer(t)
	fake.status = http.StatusInternalServerError
	ag := f.agent(t, fake, "")
	task, conv := f.task(t, ag, store.ConfirmManual, "")
	if res := runTask(t, f.s, conv, ag, "r1"); res.Error == "" {
		t.Fatalf("桩模型 500 应使运行失败: %+v", res)
	}
	if got := f.state(t, task.ID); got.status != store.TaskWaiting || got.kind != store.WaitFailed {
		t.Fatalf("运行失败应等你·失败: %s/%s", got.status, got.kind)
	}

	// 停止：桩模型阻塞，Stop 取消运行
	hold := newFakeChatServer(t)
	hold.hold = make(chan struct{})
	ag2 := f.agent(t, hold, "")
	task2, conv2 := f.task(t, ag2, store.ConfirmManual, "")
	done := make(chan *RunResult, 1)
	go func() {
		res, err := f.s.Run(context.Background(), conv2, ag2, "r2", "开始", 0, false, nil)
		if err != nil {
			t.Errorf("被停止的运行不应返回 error: %v", err)
		}
		done <- res
	}()
	select {
	case <-hold.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("运行未进入模型调用")
	}
	time.Sleep(200 * time.Millisecond) // 让运行过了 run.started
	if !f.s.Stop(conv2.ID) {
		t.Fatal("Stop 应命中活跃运行")
	}
	select {
	case res := <-done:
		if !res.Stopped {
			t.Fatalf("运行结果应 Stopped: %+v", res)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("运行未在 Stop 后收束")
	}
	if got := f.state(t, task2.ID); got.status != store.TaskTodo || got.kind != "" {
		t.Fatalf("停止后应回待开始: %s/%s", got.status, got.kind)
	}
	close(hold.hold)
}

// TestTaskRunObserverTerminalTable 其余终态经分发点落状态：paused→待开始、verify_failed /
// max_iterations→等你·待确认交付；未知原因与缺失原因按 error 回执；沙箱透传的信封载荷同样识别。
func TestTaskRunObserverTerminalTable(t *testing.T) {
	f := newTaskRunFixture(t)
	ag, err := f.st.CreateAgent(&store.Agent{Name: "无模型"})
	if err != nil {
		t.Fatal(err)
	}
	task, conv := f.task(t, ag, store.ConfirmManual, "")
	if _, _, err := f.st.ApplyTaskEvent(task.ID, store.TaskEvent{Kind: store.EvStart}, store.ActorUser, "r1"); err != nil {
		t.Fatal(err)
	}
	emit := func(data any) {
		f.s.emitAndRecord(context.Background(), conv, "r1", newEvent("run.finished", "r1", data), func(*Event) {})
	}
	emit(map[string]any{"reason": "paused"})
	if got := f.state(t, task.ID); got.status != store.TaskTodo {
		t.Fatalf("paused 应回待开始: %s", got.status)
	}
	runTaskState := func(reason string) taskState {
		if _, _, err := f.st.ApplyTaskEvent(task.ID, store.TaskEvent{Kind: store.EvStart}, store.ActorUser, "r2"); err != nil {
			t.Fatal(err)
		}
		emit(map[string]any{"reason": reason})
		return f.state(t, task.ID)
	}
	if got := runTaskState("verify_failed"); got.status != store.TaskWaiting || got.kind != store.WaitDeliverable {
		t.Fatalf("verify_failed 应等你·待确认交付: %s/%s", got.status, got.kind)
	}
	if got := runTaskState("max_iterations"); got.status != store.TaskWaiting || got.kind != store.WaitDeliverable {
		t.Fatalf("max_iterations 应等你·待确认交付: %s/%s", got.status, got.kind)
	}
	if got := runTaskState("something_else"); got.status != store.TaskWaiting || got.kind != store.WaitFailed {
		t.Fatalf("未知原因应按 error 回执: %s/%s", got.status, got.kind)
	}
	// 沙箱透传路径：载荷是 agentd 平台信封，原因在内层 data
	if _, _, err := f.st.ApplyTaskEvent(task.ID, store.TaskEvent{Kind: store.EvStart}, store.ActorUser, "r3"); err != nil {
		t.Fatal(err)
	}
	f.s.emitAndRecord(context.Background(), conv, "r3", &Event{Type: "run.finished", RunID: "r3", Ts: "t",
		Data: json.RawMessage(`{"type":"run.finished","run_id":"r3","ts":"t","data":{"reason":"completed","elapsed_ms":5}}`)}, func(*Event) {})
	if got := f.state(t, task.ID); got.status != store.TaskWaiting || got.kind != store.WaitDeliverable {
		t.Fatalf("信封载荷的 completed 应落待确认交付: %s/%s", got.status, got.kind)
	}
}

// TestRecordRunError 运行前失败补记：run.error 落库（时间线可见）并分发观察器——任务回「等你·失败」。
func TestRecordRunError(t *testing.T) {
	f := newTaskRunFixture(t)
	ag, err := f.st.CreateAgent(&store.Agent{Name: "无模型"})
	if err != nil {
		t.Fatal(err)
	}
	task, conv := f.task(t, ag, store.ConfirmManual, "")
	if _, _, err := f.st.ApplyTaskEvent(task.ID, store.TaskEvent{Kind: store.EvStart}, store.ActorUser, "r1"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Run(context.Background(), conv, ag, "r1", "开始", 0, false, nil); err == nil {
		t.Fatal("无模型智能体的运行应在装配期失败")
	}
	// Run 自身不发终态事件：任务仍进行中（发起方据返回错误补记）
	if got := f.state(t, task.ID); got.status != store.TaskInProgress {
		t.Fatalf("补记前任务应仍进行中: %s", got.status)
	}
	f.s.RecordRunError(conv, NewErrorEvent("r1", "run_failed", "model not configured"))
	if got := f.state(t, task.ID); got.status != store.TaskWaiting || got.kind != store.WaitFailed {
		t.Fatalf("补记后任务应等你·失败: %s/%s", got.status, got.kind)
	}
	events, err := f.st.ListEvents(conv.ID)
	if err != nil || len(events) != 1 || events[0].Type != "run.error" || events[0].RunID != "r1" {
		t.Fatalf("run.error 应已落库且仅一条: %+v err=%v", events, err)
	}
}

// TestTaskRunObserverReconcileOnStart 启动对账：重启掐断的进行中任务回退为待开始，其余状态不动。
func TestTaskRunObserverReconcileOnStart(t *testing.T) {
	f := newTaskRunFixture(t)
	ag, err := f.st.CreateAgent(&store.Agent{Name: "执行者"})
	if err != nil {
		t.Fatal(err)
	}
	task, _ := f.task(t, ag, store.ConfirmManual, "")
	waiting, _ := f.task(t, ag, store.ConfirmManual, "")
	if _, _, err := f.st.ApplyTaskEvent(task.ID, store.TaskEvent{Kind: store.EvStart}, store.ActorUser, "r1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.st.ApplyTaskEvent(waiting.ID, store.TaskEvent{Kind: store.EvStart}, store.ActorUser, "r1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.st.ApplyTaskEvent(waiting.ID, store.TaskEvent{Kind: store.EvSuspended, Wait: store.WaitQuestion}, store.ActorSystem, "r1"); err != nil {
		t.Fatal(err)
	}
	if n := f.obs.ReconcileOnStart(); n != 1 {
		t.Fatalf("应回退 1 个任务: %d", n)
	}
	if got := f.state(t, task.ID); got.status != store.TaskTodo {
		t.Fatalf("进行中任务应回退为待开始: %s", got.status)
	}
	if got := f.state(t, waiting.ID); got.status != store.TaskWaiting || got.kind != store.WaitQuestion {
		t.Fatalf("等你的任务不应被动: %s/%s", got.status, got.kind)
	}
	if n := f.obs.ReconcileOnStart(); n != 0 {
		t.Fatalf("二次对账应 0: %d", n)
	}
}

// TestDispatchLifecycle 分发点：登记/未登记观察器、run.started 与终态配对、观察器 panic 被兜住、
// 非生命周期事件零分发。
func TestDispatchLifecycle(t *testing.T) {
	f := newTaskRunFixture(t)
	type call struct {
		kind   string
		runID  string
		reason string
	}
	var got []call
	f.s.RunObservers = append(f.s.RunObservers, recObserver{
		onStart:    func(runID string) { got = append(got, call{"started", runID, ""}) },
		onTerminal: func(runID, reason string) { got = append(got, call{"terminal", runID, reason}) },
	}, panicObserver{})
	agent, err := f.st.CreateAgent(&store.Agent{Name: "分发"})
	if err != nil {
		t.Fatal(err)
	}
	conv, err := f.st.CreateConversation(&store.Conversation{Scope: "agent", AgentID: &agent.ID, Title: "c1"})
	if err != nil {
		t.Fatal(err)
	}
	noop := func(*Event) {}
	f.s.emitAndRecord(context.Background(), conv, "x1", newEvent("message.delta", "x1", map[string]any{"delta": "a"}), noop)
	f.s.emitAndRecord(context.Background(), conv, "x1", newEvent("run.started", "x1", nil), noop)
	f.s.emitAndRecord(context.Background(), conv, "x1", newEvent("run.error", "x1", map[string]any{"message": "boom"}), noop)
	want := []call{{"started", "x1", ""}, {"terminal", "x1", "error"}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("分发失真: got %v want %v", got, want)
	}
	// 未登记观察器：零分发零异常
	bare := NewService(f.st, nil, nil)
	bare.emitAndRecord(context.Background(), conv, "x9", newEvent("run.started", "x9", nil), noop)
}

type recObserver struct {
	onStart    func(runID string)
	onTerminal func(runID, reason string)
}

func (o recObserver) OnRunStarted(conv *store.Conversation, runID string) {
	if o.onStart != nil {
		o.onStart(runID)
	}
}

func (o recObserver) OnRunTerminal(conv *store.Conversation, runID, reason string) {
	if o.onTerminal != nil {
		o.onTerminal(runID, reason)
	}
}

type panicObserver struct{}

func (panicObserver) OnRunStarted(conv *store.Conversation, runID string) { panic("observer boom") }
func (panicObserver) OnRunTerminal(conv *store.Conversation, runID, reason string) {
	panic("observer boom")
}

// TestResolveWorkRootTaskDirPriority 目录解析优先级：任务目录 > 智能体目录 > 平台默认目录；
// 非法/相对路径的任务目录回落；任务详情回执取同一解析。
func TestResolveWorkRootTaskDirPriority(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	agentRoot := t.TempDir()
	asm := &Assembler{Store: st, AgentFilesRoot: agentRoot}
	ag, err := st.CreateAgent(&store.Agent{Name: "有目录", WorkDir: filepath.Join(t.TempDir(), "agent-dir")})
	if err != nil {
		t.Fatal(err)
	}
	taskDir := filepath.Join(t.TempDir(), "task-dir")
	if got := asm.resolveWorkRoot(assembleScope{}, ag); got != fsutil.NormalizeDir(ag.WorkDir) {
		t.Fatalf("无任务目录应用智能体目录: %q", got)
	}
	if got := asm.resolveWorkRoot(assembleScope{TaskWorkDir: taskDir}, ag); got != taskDir {
		t.Fatalf("任务目录应居首: %q", got)
	}
	// taskWorkDir 归一化与校验
	if taskWorkDir("relative/x") != "" || taskWorkDir("") != "" {
		t.Fatalf("相对/空目录应回落空")
	}
	if got := taskWorkDir(filepath.ToSlash(taskDir)); got != taskDir {
		t.Fatalf("归一化失真: %q", got)
	}
	// 回执：未启动任务按 任务目录 > 智能体目录
	eng, _ := st.CreateEngineering(&store.Engineering{Name: "工程"})
	task, _ := st.CreateTask(&store.Task{EngineeringID: eng.ID, Title: "目录", AssigneeID: ag.ID})
	if got := asm.TaskWorkRootOf(task, nil); got != fsutil.NormalizeDir(ag.WorkDir) {
		t.Fatalf("回执生效目录应=智能体目录: %q", got)
	}
	conv, _ := st.CreateConversation(&store.Conversation{Scope: "agent", AgentID: &ag.ID, Title: "t"})
	if _, _, err := st.BindTaskConversation(task.ID, conv.ID); err != nil {
		t.Fatal(err)
	}
	if conv, err = st.GetConversation(conv.ID); err != nil { // 重读：带上反向指针
		t.Fatal(err)
	}
	if got := asm.TaskWorkDirOf(conv); got != "" {
		t.Fatalf("任务未填目录时应为空: %q", got)
	}
	if _, err := st.DB.Exec(`UPDATE task SET work_dir=? WHERE id=?`, filepath.ToSlash(taskDir), task.ID); err != nil {
		t.Fatal(err)
	}
	task, _ = st.GetTask(task.ID)
	if got := asm.TaskWorkRootOf(task, nil); got != fsutil.NormalizeDir(taskDir) {
		t.Fatalf("回执生效目录应=任务目录: %q", got)
	}
	if got := asm.TaskWorkRootOf(task, conv); got != fsutil.NormalizeDir(taskDir) {
		t.Fatalf("绑定会话回执生效目录应=任务目录: %q", got)
	}
	if got := asm.TaskWorkDirOf(conv); got != fsutil.NormalizeDir(taskDir) {
		t.Fatalf("绑定会话应取到任务目录: %q", got)
	}
	proj, _ := st.CreateProject(&store.Project{Name: "团队"})
	pconv, _ := st.CreateConversation(&store.Conversation{Scope: "project", ProjectID: &proj.ID, Title: "p"})
	if _, err := st.DB.Exec(`UPDATE conversation SET task_id=? WHERE id=?`, task.ID, pconv.ID); err != nil {
		t.Fatal(err)
	}
	if pconv, err = st.GetConversation(pconv.ID); err != nil {
		t.Fatal(err)
	}
	if got := asm.TaskWorkDirOf(pconv); got != "" {
		t.Fatalf("项目会话不取任务目录: %q", got)
	}
}

// TestInstructionSegmentsTaskBrief 透镜分段：task_brief / task_workdir 两个来源头登记在册，
// 简报段与目录说明在指令里各成一段。
func TestInstructionSegmentsTaskBrief(t *testing.T) {
	task := &store.Task{Title: "  T  ", Description: "  目标D  ", Acceptance: []string{"  ", "A1", "", "A2"}}
	brief := taskBrief(task, nil)
	for _, want := range []string{"# 当前任务", "标题：T", "目标：目标D", "验收标准：\n1. A1\n2. A2\n", "交付要求：", "<deliverable>{\"summary\""} {
		if !strings.Contains(brief, want) {
			t.Fatalf("简报段缺 %q:\n%s", want, brief)
		}
	}
	if strings.Contains(brief, "3. ") {
		t.Fatalf("空白验收项应被剔除:\n%s", brief)
	}
	asm := &Assembler{}
	ag := &store.Agent{Name: "甲"}
	inst := asm.composeInstructionWithScope(ag, assembleScope{Task: task, TaskWorkDir: `/tmp/wd`})
	segs := instructionSegments(inst)
	sources := map[string]string{}
	for _, s := range segs {
		if src, ok := s["source"].(string); ok {
			sources[src] = fmt.Sprint(s["text"])
		}
	}
	if !strings.Contains(sources["task_brief"], "标题：T") {
		t.Fatalf("透镜应含 task_brief 段: %v", sources)
	}
	if !strings.Contains(sources["task_workdir"], "/tmp/wd") {
		t.Fatalf("透镜应含 task_workdir 段: %v", sources)
	}
	// 非任务会话：两段都不出现
	plain := asm.composeInstructionWithScope(ag, assembleScope{})
	if strings.Contains(plain, "# 当前任务") || strings.Contains(plain, "# 任务工作目录") {
		t.Fatalf("非任务会话不应出现任务段")
	}
}

// TestTaskRunObserverPlanHold REQ-642 T7：计划驱动父任务的交付型收束闸——路线图待确认保持
// waiting·decision、阶段链在跑保持进行中（不落父任务交付卡）；全部子任务终态后的收束
// （整体确认打回后的重交付轮）正常走交付转移。
func TestTaskRunObserverPlanHold(t *testing.T) {
	f := newTaskRunFixture(t)
	fake := newFakeChatServer(t)
	ag := f.agent(t, fake, "")
	task, conv := f.task(t, ag, store.ConfirmManual, "")
	plan := &store.StagePlan{Complexity: "high", Split: true, Stages: []store.StageGate{
		{Name: "S1", Gate: store.GateConfirm, Subtasks: []store.StageSubtask{{Title: "a", Goal: "ga", Acceptance: []string{"ac"}}}},
		{Name: "S2", Gate: store.GateConfirm, Subtasks: []store.StageSubtask{{Title: "b", Goal: "gb", Acceptance: []string{"ac"}}}},
	}}
	if err := f.st.SetTaskPlan(task.ID, plan); err != nil {
		t.Fatal(err)
	}
	// ① 提案轮收束：父任务 waiting·decision（plan_propose 落的等待）→ completed 不改状态、不落交付卡
	if _, _, err := f.st.ApplyTaskEvent(task.ID, store.TaskEvent{Kind: store.EvStart}, store.ActorUser, "r1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.st.ApplyTaskEvent(task.ID, store.TaskEvent{Kind: store.EvSuspended, Wait: store.WaitDecision}, store.ActorSystem, "r1"); err != nil {
		t.Fatal(err)
	}
	f.obs.OnRunTerminal(conv, "r1", store.RunCompleted)
	if got := f.state(t, task.ID); got.status != store.TaskWaiting || got.kind != store.WaitDecision {
		t.Fatalf("路线图待确认应保持等你·裁决: %s/%s", got.status, got.kind)
	}
	if got, _ := f.st.GetTask(task.ID); len(got.Deliverable) != 0 {
		t.Fatalf("提案轮不应落父任务交付卡: %s", string(got.Deliverable))
	}
	// ② 落实轮收束：父任务进行中＋有未完子任务 → completed 不改状态
	if _, _, err := f.st.ApplyTaskEvent(task.ID, store.TaskEvent{Kind: store.EvRunStarted}, store.ActorSystem, "r2"); err != nil {
		t.Fatal(err)
	}
	sub, err := f.st.CreateSubtask(task, 1, store.StageSubtask{Title: "a", Goal: "ga", Acceptance: []string{"ac"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.st.ApplyTaskEvent(sub.ID, store.TaskEvent{Kind: store.EvStart}, store.ActorUser, "rs"); err != nil {
		t.Fatal(err)
	}
	f.obs.OnRunTerminal(conv, "r2", store.RunCompleted)
	if got := f.state(t, task.ID); got.status != store.TaskInProgress {
		t.Fatalf("阶段链在跑应保持进行中: %s/%s", got.status, got.kind)
	}
	// ③ 全部子任务终态后的收束（重交付轮）：completed → 等你·待确认交付＋交付卡
	if _, _, err := f.st.ApplyTaskEvent(sub.ID, store.TaskEvent{Kind: store.EvUserCancel}, store.ActorUser, ""); err != nil {
		t.Fatal(err)
	}
	if n, err := f.st.ParentUnfinishedChildren(task.ID); err != nil || n != 0 {
		t.Fatalf("子任务取消后应无未完子任务: n=%d err=%v", n, err)
	}
	f.obs.OnRunTerminal(conv, "r3", store.RunCompleted)
	if got := f.state(t, task.ID); got.status != store.TaskWaiting || got.kind != store.WaitDeliverable {
		t.Fatalf("重交付轮应等你·待确认交付: %s/%s", got.status, got.kind)
	}
	if got, _ := f.st.GetTask(task.ID); len(got.Deliverable) == 0 {
		t.Fatal("重交付轮应落父任务交付卡")
	}
	// ④ 失败收束不受闸保护：error → 等你·失败
	if _, _, err := f.st.ApplyTaskEvent(task.ID, store.TaskEvent{Kind: store.EvRunStarted}, store.ActorSystem, "r4"); err != nil {
		t.Fatal(err)
	}
	f.obs.OnRunTerminal(conv, "r4", store.RunError)
	if got := f.state(t, task.ID); got.status != store.TaskWaiting || got.kind != store.WaitFailed {
		t.Fatalf("运行失败应等你·失败: %s/%s", got.status, got.kind)
	}
}
