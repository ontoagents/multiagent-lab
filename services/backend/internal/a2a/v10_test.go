package a2a

// REQ-659-ae9c/M467-ae9c：A2A v1.0 线格式单测——同一套任务核心按 A2A-Version 出两套线格式。
// 黄金样例（请求原文→应答形态）对照官方规范 v1.0.1（specification.md §5/§6/§9.5、a2a.proto）：
// 方法名 PascalCase、Part 无 kind 判别字段、状态与角色用枚举名、SendMessage 缺省阻塞、
// 流式帧 statusUpdate／artifactUpdate、错误带 google.rpc.ErrorInfo 明细。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// v10TimestampRe 规范 §5.6.1 的 ISO 8601 UTC 毫秒形态。
var v10TimestampRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z$`)

// newV10Fixture 一个智能体＋可注入执行器的端点服务（run 可为 nil）。
func newV10Fixture(t *testing.T, run RunFunc) (*Service, *store.Store, *store.Agent) {
	t.Helper()
	db, err := store.Open(t.TempDir() + "/t.db")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	agent, err := db.CreateAgent(&store.Agent{Name: "一零测试智能体", Description: "d"})
	if err != nil {
		t.Fatalf("create agent: %v", err)
	}
	svc := New(db)
	svc.RunFunc = run
	return svc, db, agent
}

// rawRPC 不带断言的 JSON-RPC 调用（可在其它 goroutine 里跑）；ver 为空＝不带版本头。
func rawRPC(svc *Service, agentID, body, ver, query string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/a2a/agents/"+agentID+query, strings.NewReader(body))
	if ver != "" {
		req.Header.Set("A2A-Version", ver)
	}
	rec := httptest.NewRecorder()
	svc.HandleRPC(rec, req, agentID)
	return rec
}

// callRPC 调用并解码，返回（HTTP 状态码, 应答对象, 应答原文）。
func callRPC(t *testing.T, svc *Service, agentID, body, ver, query string) (int, map[string]any, string) {
	t.Helper()
	rec := rawRPC(svc, agentID, body, ver, query)
	raw := rec.Body.String()
	var out map[string]any
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("应答应为 JSON 对象: %v（%s）", err, raw)
	}
	return rec.Code, out, raw
}

func asMap(t *testing.T, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("应为 JSON 对象，得 %T: %v", v, v)
	}
	return m
}

func asArr(t *testing.T, v any) []any {
	t.Helper()
	a, ok := v.([]any)
	if !ok {
		t.Fatalf("应为 JSON 数组，得 %T: %v", v, v)
	}
	return a
}

func statusOf(t *testing.T, task map[string]any) map[string]any {
	t.Helper()
	return asMap(t, task["status"])
}

// textOf 消息（或产物）首个文本 Part 的文本。
func textOf(t *testing.T, msg map[string]any) string {
	t.Helper()
	parts := asArr(t, msg["parts"])
	if len(parts) == 0 {
		t.Fatalf("消息缺 parts: %v", msg)
	}
	s, _ := asMap(t, parts[0])["text"].(string)
	return s
}

// sendTask 取 SendMessage 应答里的任务（1.0 的 SendMessageResponse＝{task} 包装）。
func sendTask(t *testing.T, out map[string]any) map[string]any {
	t.Helper()
	result := asMap(t, out["result"])
	if len(result) != 1 {
		t.Fatalf("SendMessage 应答应只含 task（SendMessageResponse）: %v", result)
	}
	return asMap(t, result["task"])
}

func errorOf(t *testing.T, out map[string]any) map[string]any {
	t.Helper()
	e, ok := out["error"].(map[string]any)
	if !ok {
		t.Fatalf("应回 JSON-RPC error: %v", out)
	}
	return e
}

// v10SendBody 1.0 的 SendMessage 请求原文；extraConfig 追加在 configuration 里（可为空）。
func v10SendBody(text, extraConfig string) string {
	return `{"jsonrpc":"2.0","id":"s","method":"SendMessage","params":{"message":{"role":"ROLE_USER","messageId":"m-1","parts":[{"text":"` +
		text + `"}]},"configuration":{` + extraConfig + `}}}`
}

// v10GetBody GetTask 请求原文；extra 追加在 params 里（可为空）。
func v10GetBody(taskID, extra string) string {
	return `{"jsonrpc":"2.0","id":"g","method":"GetTask","params":{"id":"` + taskID + `"` + extra + `}}`
}

func v10CancelBody(taskID string) string {
	return `{"jsonrpc":"2.0","id":"c","method":"CancelTask","params":{"id":"` + taskID + `"}}`
}

func v10StreamBody(text string) string {
	return `{"jsonrpc":"2.0","id":7,"method":"SendStreamingMessage","params":{"message":{"role":"ROLE_USER","messageId":"m-1","parts":[{"text":"` +
		text + `"}]}}}`
}

// waitV10State 轮询 GetTask 到目标状态，返回该状态的任务。
func waitV10State(t *testing.T, svc *Service, agentID, taskID, want string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(30 * time.Millisecond)
		_, out, _ := callRPC(t, svc, agentID, v10GetBody(taskID, ""), Version10, "")
		if task, ok := out["result"].(map[string]any); ok && statusOf(t, task)["state"] == want {
			return task
		}
	}
	t.Fatalf("任务未在时限内到达 %s", want)
	return nil
}

// assertErrorInfo 1.0 规范错误（§9.5）：错误码、data 数组里的一条 google.rpc.ErrorInfo、metadata 逐键核对。
// wantReason 为空＝标准 JSON-RPC 错误，不应带明细。
func assertErrorInfo(t *testing.T, e map[string]any, wantCode float64, wantReason string, wantMeta map[string]string) {
	t.Helper()
	if e["code"] != wantCode {
		t.Fatalf("错误码应为 %.0f: %v", wantCode, e)
	}
	data, _ := e["data"].([]any)
	if wantReason == "" {
		if len(data) != 0 {
			t.Fatalf("标准 JSON-RPC 错误不应带明细: %v", e)
		}
		return
	}
	if len(data) != 1 {
		t.Fatalf("错误明细应恰有一条: %v", e)
	}
	info := asMap(t, data[0])
	if info["@type"] != "type.googleapis.com/google.rpc.ErrorInfo" || info["reason"] != wantReason ||
		info["domain"] != "a2a-protocol.org" {
		t.Fatalf("错误明细不符: %v", info)
	}
	meta, _ := info["metadata"].(map[string]any)
	for k, want := range wantMeta {
		if meta[k] != want {
			t.Fatalf("错误明细 metadata.%s 应为 %q: %v", k, want, info)
		}
	}
}

// gateRun 可放行的执行器：进入即关 started，等 release（或 ctx 取消）才返回。
type gateRun struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func newGateRun() *gateRun {
	return &gateRun{started: make(chan struct{}), release: make(chan struct{})}
}

func (g *gateRun) run(ctx context.Context, _ *store.Conversation, _ *store.Agent, _ string, input string) (string, error) {
	g.once.Do(func() { close(g.started) })
	select {
	case <-g.release:
		return "完成：" + input, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// waitRunDone 等后台执行收尾（任务 done 信号关闭）。
func waitRunDone(t *testing.T, svc *Service, taskID string) {
	t.Helper()
	svc.mu.Lock()
	ch := svc.tasks[taskID].done
	svc.mu.Unlock()
	if ch == nil {
		t.Fatalf("任务 %s 没有后台执行", taskID)
	}
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatal("后台执行未在时限内收尾")
	}
}

func echoRun(_ context.Context, _ *store.Conversation, _ *store.Agent, _ string, input string) (string, error) {
	return "回复：" + input, nil
}

// TestV10GoldenBlockingSend 规范 §9.4.1 的 SendMessage 请求原文打进来：缺省阻塞，应答是 {task} 包装的
// 终态任务——无 kind 判别字段、枚举名、ISO 8601 毫秒时间戳、产物带必填的 artifactId、history 带 ROLE_*。
func TestV10GoldenBlockingSend(t *testing.T) {
	svc, _, agent := newV10Fixture(t, echoRun)
	code, out, raw := callRPC(t, svc, agent.ID, v10SendBody("你好", `"returnImmediately":false`), Version10, "")
	if code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", code, raw)
	}
	if strings.Contains(raw, `"kind"`) {
		t.Fatalf("1.0 线格式不应带 kind 判别字段: %s", raw)
	}
	if out["jsonrpc"] != "2.0" || out["id"] != "s" {
		t.Fatalf("应答应回显 jsonrpc 与 id: %v", out)
	}
	task := sendTask(t, out)
	for _, k := range []string{"kind", "metadata"} {
		if _, has := task[k]; has {
			t.Fatalf("任务不应带 %s: %v", k, task)
		}
	}
	taskID, _ := task["id"].(string)
	if taskID == "" || task["contextId"] == "" {
		t.Fatalf("任务应带 id 与 contextId: %v", task)
	}
	st := statusOf(t, task)
	if st["state"] != "TASK_STATE_COMPLETED" {
		t.Fatalf("阻塞发送应回终态: %v", task)
	}
	if ts, _ := st["timestamp"].(string); !v10TimestampRe.MatchString(ts) {
		t.Fatalf("时间戳应为 ISO 8601 UTC 毫秒形态: %q", ts)
	}
	art := asMap(t, asArr(t, task["artifacts"])[0])
	if art["artifactId"] == "" {
		t.Fatalf("产物的 artifactId 必填: %v", art)
	}
	part := asMap(t, asArr(t, art["parts"])[0])
	if part["text"] != "回复：你好" || part["mediaType"] != "text/plain" {
		t.Fatalf("文本 Part 不符: %v", part)
	}
	hist := asArr(t, task["history"])
	if len(hist) != 2 {
		t.Fatalf("history 应为用户与助手两条: %v", hist)
	}
	u, a := asMap(t, hist[0]), asMap(t, hist[1])
	if u["role"] != "ROLE_USER" || u["messageId"] != "m-1" || a["role"] != "ROLE_AGENT" || a["messageId"] == "" {
		t.Fatalf("history 的角色与 messageId 不符: %v", hist)
	}
	if u["taskId"] != taskID || a["taskId"] != taskID || u["contextId"] != task["contextId"] {
		t.Fatalf("history 应带 taskId 与 contextId: %v", hist)
	}
	if textOf(t, u) != "你好" || textOf(t, a) != "回复：你好" {
		t.Fatalf("history 文本不符: %v", hist)
	}
}

func TestV10SendBlocksByDefault(t *testing.T) {
	g := newGateRun()
	svc, _, agent := newV10Fixture(t, g.run)
	recCh := make(chan *httptest.ResponseRecorder, 1)
	go func() { recCh <- rawRPC(svc, agent.ID, v10SendBody("慢任务", ""), Version10, "") }()
	<-g.started
	select {
	case rec := <-recCh:
		t.Fatalf("缺省应阻塞到终态，却提前应答: %s", rec.Body.String())
	case <-time.After(300 * time.Millisecond):
	}
	close(g.release)
	select {
	case rec := <-recCh:
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		if task := sendTask(t, out); statusOf(t, task)["state"] != "TASK_STATE_COMPLETED" {
			t.Fatalf("放行后应回终态: %v", task)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("放行后应答未返回")
	}
}

func TestV10ReturnImmediatelyAndHistoryLength(t *testing.T) {
	g := newGateRun()
	svc, _, agent := newV10Fixture(t, g.run)
	_, out, _ := callRPC(t, svc, agent.ID, v10SendBody("快任务", `"returnImmediately":true`), Version10, "")
	task := sendTask(t, out)
	if statusOf(t, task)["state"] != "TASK_STATE_WORKING" {
		t.Fatalf("returnImmediately 应立即回 working 态: %v", task)
	}
	if _, has := task["artifacts"]; has {
		t.Fatalf("刚建立的任务不应带产物: %v", task)
	}
	taskID, _ := task["id"].(string)
	<-g.started

	// GetTask 直出任务（无 {task} 包装）；未完成没有 history
	_, out, _ = callRPC(t, svc, agent.ID, v10GetBody(taskID, ""), Version10, "")
	got := asMap(t, out["result"])
	if _, has := got["task"]; has {
		t.Fatalf("GetTask 应直出任务: %v", out)
	}
	if statusOf(t, got)["state"] != "TASK_STATE_WORKING" || got["history"] != nil {
		t.Fatalf("执行中的任务快照不符: %v", got)
	}
	close(g.release)
	done := waitV10State(t, svc, agent.ID, taskID, "TASK_STATE_COMPLETED")
	if n := len(asArr(t, done["history"])); n != 2 {
		t.Fatalf("终态 history 应为两条，得 %d", n)
	}

	// historyLength：0＝不带；1＝最近 1 条；不给＝全量
	_, out, _ = callRPC(t, svc, agent.ID, v10GetBody(taskID, `,"historyLength":0`), Version10, "")
	if got := asMap(t, out["result"]); got["history"] != nil {
		t.Fatalf("historyLength=0 应不带 history: %v", got)
	}
	_, out, _ = callRPC(t, svc, agent.ID, v10GetBody(taskID, `,"historyLength":1`), Version10, "")
	last := asArr(t, asMap(t, out["result"])["history"])
	if len(last) != 1 || asMap(t, last[0])["role"] != "ROLE_AGENT" || textOf(t, asMap(t, last[0])) != "完成：快任务" {
		t.Fatalf("historyLength=1 应只留最近一条: %v", last)
	}
}

func TestV10SendHistoryLength(t *testing.T) {
	svc, _, agent := newV10Fixture(t, echoRun)
	_, out, _ := callRPC(t, svc, agent.ID, v10SendBody("你好", `"historyLength":0`), Version10, "")
	if task := sendTask(t, out); task["history"] != nil {
		t.Fatalf("historyLength=0 的发送应答不应带 history: %v", task)
	}
	_, out, _ = callRPC(t, svc, agent.ID, v10SendBody("再见", `"historyLength":1`), Version10, "")
	task := sendTask(t, out)
	if hist := asArr(t, task["history"]); len(hist) != 1 || asMap(t, hist[0])["role"] != "ROLE_AGENT" {
		t.Fatalf("historyLength=1 的发送应答应只留最近一条: %v", hist)
	}
}

// TestV10BlockingSendSurvivesClientDisconnect 阻塞期间客户端断连：不应答，但任务照常跑完，之后可经 GetTask 查到。
func TestV10BlockingSendSurvivesClientDisconnect(t *testing.T) {
	g := newGateRun()
	svc, _, agent := newV10Fixture(t, g.run)
	req := httptest.NewRequest(http.MethodPost, "/api/a2a/agents/"+agent.ID, strings.NewReader(v10SendBody("断连", "")))
	req.Header.Set("A2A-Version", Version10)
	ctx, cancel := context.WithCancel(req.Context())
	defer cancel()
	rec := httptest.NewRecorder()
	finished := make(chan struct{})
	go func() {
		svc.HandleRPC(rec, req.WithContext(ctx), agent.ID)
		close(finished)
	}()
	<-g.started
	cancel()
	select {
	case <-finished:
	case <-time.After(3 * time.Second):
		t.Fatal("断连后阻塞的发送应随即返回")
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("断连后不应再写应答: %s", rec.Body.String())
	}
	close(g.release)
	svc.mu.Lock()
	var taskID string
	for id, task := range svc.tasks {
		if task.AgentID == agent.ID {
			taskID = id
		}
	}
	svc.mu.Unlock()
	if taskID == "" {
		t.Fatal("任务应仍在服务端")
	}
	waitRunDone(t, svc, taskID)
	waitV10State(t, svc, agent.ID, taskID, "TASK_STATE_COMPLETED")
}

func TestV10CancelTask(t *testing.T) {
	g := newGateRun()
	svc, _, agent := newV10Fixture(t, g.run)
	stopped := make(chan string, 1)
	svc.Stop = func(conversationID string) bool {
		stopped <- conversationID
		return true
	}
	_, out, _ := callRPC(t, svc, agent.ID, v10SendBody("要取消", `"returnImmediately":true`), Version10, "")
	task := sendTask(t, out)
	taskID, _ := task["id"].(string)
	<-g.started
	_, out, _ = callRPC(t, svc, agent.ID, v10CancelBody(taskID), Version10, "")
	canceled := asMap(t, out["result"]) // CancelTask 直出任务
	if statusOf(t, canceled)["state"] != "TASK_STATE_CANCELED" || canceled["id"] != taskID ||
		canceled["contextId"] != task["contextId"] {
		t.Fatalf("取消应回 CANCELED 态任务: %v", out)
	}
	select {
	case convID := <-stopped:
		if convID != task["contextId"] {
			t.Fatalf("打断钩子应收到会话 id %v，得 %s", task["contextId"], convID)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("取消应经会话粒度的打断钩子")
	}
	// 执行器随后才返回：收尾不得覆写 canceled 终态
	close(g.release)
	waitRunDone(t, svc, taskID)
	if got := waitV10State(t, svc, agent.ID, taskID, "TASK_STATE_CANCELED"); got["artifacts"] != nil {
		t.Fatalf("被取消的任务不应带产物: %v", got)
	}
	// 终态再取消 → TaskNotCancelable（-32002）＋ErrorInfo
	_, out, _ = callRPC(t, svc, agent.ID, v10CancelBody(taskID), Version10, "")
	assertErrorInfo(t, errorOf(t, out), errTaskNotCancelable, "TASK_NOT_CANCELABLE", nil)
}

func TestV10InputRequiredAndResume(t *testing.T) {
	svc, db, agent := newV10Fixture(t, nil)
	svc.RunFunc = func(_ context.Context, conv *store.Conversation, _ *store.Agent, _ string, input string) (string, error) {
		if strings.Contains(input, "需要澄清") {
			q := `{"kind":"ask_human","question":"请提供目标语言","choices":["中文","英文"],"run_id":"r1"}`
			_ = db.SetConversationInterruptState(conv.ID, q, "ask_human")
		}
		return "等待人工输入", nil
	}
	resumed := make(chan string, 1)
	svc.ResumeFunc = func(_ context.Context, conv *store.Conversation, _ *store.Agent, _ string, input string) (string, error) {
		_ = db.SetConversationInterruptState(conv.ID, "", "resume")
		resumed <- input
		return "答案已收到并完成", nil
	}

	// ① 缺省阻塞在挂起态返回：INPUT_REQUIRED，问题文本经 status.message 外发
	_, out, _ := callRPC(t, svc, agent.ID, v10SendBody("需要澄清的任务", ""), Version10, "")
	task := sendTask(t, out)
	st := statusOf(t, task)
	if st["state"] != "TASK_STATE_INPUT_REQUIRED" {
		t.Fatalf("ask_human 挂起应回挂起态: %v", task)
	}
	msg := asMap(t, st["message"])
	if msg["role"] != "ROLE_AGENT" || msg["messageId"] == "" {
		t.Fatalf("挂起态的问题应是 ROLE_AGENT 消息: %v", st)
	}
	if q := textOf(t, msg); !strings.Contains(q, "请提供目标语言") || !strings.Contains(q, "中文") {
		t.Fatalf("问题文本（含选项）应外发: %q", q)
	}
	if _, has := task["artifacts"]; has {
		t.Fatalf("挂起态没有产物: %v", task)
	}

	// ② 同 contextId 携答案再发 → 续跑 → completed
	body := `{"jsonrpc":"2.0","id":"r","method":"SendMessage","params":{"message":{"role":"ROLE_USER","messageId":"m-2","contextId":"` +
		task["contextId"].(string) + `","parts":[{"text":"英文"}]}}}`
	_, out, _ = callRPC(t, svc, agent.ID, body, Version10, "")
	done := sendTask(t, out)
	if statusOf(t, done)["state"] != "TASK_STATE_COMPLETED" {
		t.Fatalf("携答案续跑应回终态: %v", done)
	}
	if got := textOf(t, asMap(t, asArr(t, done["artifacts"])[0])); got != "答案已收到并完成" {
		t.Fatalf("续跑产物不符: %s", got)
	}
	select {
	case got := <-resumed:
		if got != "英文" {
			t.Fatalf("答案应经续跑执行器收到「英文」，得 %q", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("携答案再发应走续跑执行器")
	}
}

func TestV10ErrorShapes(t *testing.T) {
	svc, _, agent := newV10Fixture(t, func(context.Context, *store.Conversation, *store.Agent, string, string) (string, error) {
		return "不应到达", nil
	})
	approval, err := svc.Store.CreateAgent(&store.Agent{Name: "审批档智能体", Description: "d", ToolApproval: "danger"})
	if err != nil {
		t.Fatal(err)
	}
	const send03 = `{"jsonrpc":"2.0","id":"a","method":"message/send","params":{"message":{"role":"user","kind":"message","messageId":"m","parts":[{"kind":"text","text":"委派"}]}}}`
	cases := []struct {
		name, agentID, raw, ver string
		busy                    bool
		code                    float64
		reason                  string
		meta                    map[string]string
	}{
		{"任务不存在", agent.ID, `{"jsonrpc":"2.0","id":"a","method":"GetTask","params":{"id":"nope"}}`, Version10, false,
			errTaskNotFound, "TASK_NOT_FOUND", map[string]string{"taskId": "nope"}},
		{"取消不存在的任务", agent.ID, v10CancelBody("nope"), Version10, false,
			errTaskNotFound, "TASK_NOT_FOUND", map[string]string{"taskId": "nope"}},
		{"缺参数是标准错误", agent.ID, `{"jsonrpc":"2.0","id":"a","method":"GetTask","params":{}}`, Version10, false,
			errInvalidParams, "", nil},
		{"未知方法是标准错误", agent.ID, `{"jsonrpc":"2.0","id":"a","method":"Frobnicate"}`, Version10, false,
			errMethodNotSupported, "", nil},
		{"规范有而未实现的操作", agent.ID, `{"jsonrpc":"2.0","id":"a","method":"ListTasks","params":{}}`, Version10, false,
			errUnsupportedOp, "UNSUPPORTED_OPERATION", map[string]string{"operation": "ListTasks"}},
		{"订阅未实现", agent.ID, `{"jsonrpc":"2.0","id":"a","method":"SubscribeToTask","params":{"id":"x"}}`, Version10, false,
			errUnsupportedOp, "UNSUPPORTED_OPERATION", map[string]string{"operation": "SubscribeToTask"}},
		{"版本不支持", agent.ID, v10SendBody("委派", ""), "2.0", false,
			errVersionNotSupported, "VERSION_NOT_SUPPORTED", map[string]string{"requestedVersion": "2.0"}},
		{"版本须是主次两段", agent.ID, v10SendBody("委派", ""), "1", false,
			errVersionNotSupported, "VERSION_NOT_SUPPORTED", map[string]string{"requestedVersion": "1"}},
		{"会话忙", agent.ID, v10SendBody("委派", ""), Version10, true,
			errUnsupportedOp, "UNSUPPORTED_OPERATION", map[string]string{"cause": "conversation_busy"}},
		{"审批档闸门", approval.ID, v10SendBody("委派", ""), Version10, false,
			errUnsupportedOp, "UNSUPPORTED_OPERATION", map[string]string{"cause": "tool_approval_required", "tool_approval": "danger"}},
		{"旧线格式的会话忙码不变", agent.ID, send03, Version03, true, errConversationBusy, "", nil},
		{"旧线格式的审批闸门码不变", approval.ID, send03, Version03, false, errApprovalRequired, "", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			svc.Busy = nil
			if c.busy {
				svc.Busy = func(string) bool { return true }
			}
			_, out, _ := callRPC(t, svc, c.agentID, c.raw, c.ver, "")
			assertErrorInfo(t, errorOf(t, out), c.code, c.reason, c.meta)
		})
	}
	svc.Busy = nil

	// 版本不支持的明细列出本端点支持的版本；版本也可经查询参数给
	_, out, _ := callRPC(t, svc, agent.ID, v10SendBody("委派", ""), "", "?A2A-Version=2.0")
	e := errorOf(t, out)
	assertErrorInfo(t, e, errVersionNotSupported, "VERSION_NOT_SUPPORTED", map[string]string{"requestedVersion": "2.0"})
	meta := asMap(t, asMap(t, asArr(t, e["data"])[0])["metadata"])
	if sv, _ := meta["supportedVersions"].(string); !strings.Contains(sv, Version10) || !strings.Contains(sv, Version03) {
		t.Fatalf("明细应列出支持的版本: %v", e)
	}
}

func TestVersionNegotiation(t *testing.T) {
	svc, _, agent := newV10Fixture(t, echoRun)
	send := func(text, ver, query, method string) map[string]any {
		t.Helper()
		body := `{"jsonrpc":"2.0","id":"n","method":"` + method + `","params":{"message":{"role":"ROLE_USER","messageId":"m","parts":[{"text":"` +
			text + `"}]}}}`
		_, out, _ := callRPC(t, svc, agent.ID, body, ver, query)
		return out
	}
	// 1.0：应答是 {task} 包装＋枚举名
	if task := sendTask(t, send("一零", Version10, "", "SendMessage")); statusOf(t, task)["state"] != "TASK_STATE_COMPLETED" {
		t.Fatalf("1.0 应阻塞到终态: %v", task)
	}
	// 补丁号不参与协商：1.0.1 按 1.0
	if task := sendTask(t, send("补丁号", "1.0.1", "", "SendMessage")); statusOf(t, task)["state"] != "TASK_STATE_COMPLETED" {
		t.Fatalf("1.0.1 应按 1.0 处理: %v", task)
	}
	// 0.3 线格式不变：任务直出、kebab-case 状态、kind 判别字段（带不带新方法名都一样）
	for _, method := range []string{"message/send", "SendMessage"} {
		task := asMap(t, send("零三", Version03, "", method)["result"])
		if task["kind"] != "task" || statusOf(t, task)["state"] != "working" {
			t.Fatalf("0.3 线格式不符（%s）: %v", method, task)
		}
	}
	// 没带版本头＝0.3
	task := asMap(t, send("缺省版本", "", "", "message/send")["result"])
	if task["kind"] != "task" {
		t.Fatalf("空版本应按 0.3: %v", task)
	}
	// 旧方法名＋显式 1.0、或版本经查询参数给：按 1.0 线格式应答
	for _, c := range []struct{ ver, query, method string }{{Version10, "", "message/send"}, {"", "?A2A-Version=1.0", "SendMessage"}} {
		if task := sendTask(t, send("别名", c.ver, c.query, c.method)); statusOf(t, task)["state"] != "TASK_STATE_COMPLETED" {
			t.Fatalf("应按 1.0 线格式应答（%s）: %v", c.method, task)
		}
	}
	// 没带版本却用了 1.0 的方法名：按 1.0 的错误形态应答；0.3 的方法名照旧
	_, out, _ := callRPC(t, svc, agent.ID, v10GetBody("nope", ""), "", "")
	assertErrorInfo(t, errorOf(t, out), errTaskNotFound, "TASK_NOT_FOUND", map[string]string{"taskId": "nope"})
	_, out, _ = callRPC(t, svc, agent.ID, `{"jsonrpc":"2.0","id":"n","method":"tasks/get","params":{"id":"nope"}}`, "", "")
	assertErrorInfo(t, errorOf(t, out), errTaskNotFound, "", nil)
}

func TestV10StreamFrames(t *testing.T) {
	t.Run("completed", func(t *testing.T) {
		svc, _, agent := newV10Fixture(t, nil)
		svc.RunStreamFunc = func(ctx context.Context, conv *store.Conversation, a *store.Agent, runID, input string, onProgress func(string)) (string, error) {
			onProgress("部分")                   // 首个增量立即出帧
			time.Sleep(600 * time.Millisecond) // 跨过 500ms 节流窗
			onProgress("部分答复完整")
			return "部分答复完整", nil
		}
		rec := rawRPC(svc, agent.ID, v10StreamBody("流式"), Version10, "")
		if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
			t.Fatalf("应回 SSE Content-Type: %s", ct)
		}
		raw := rec.Body.String()
		for _, absent := range []string{`"kind"`, `"final"`, `"taskStatusUpdate"`} {
			if strings.Contains(raw, absent) {
				t.Fatalf("1.0 流式帧不应带 %s: %s", absent, raw)
			}
		}
		frames := parseSSEEvents(t, raw)
		if len(frames) != 5 {
			t.Fatalf("应为 task＋三条 artifactUpdate＋statusUpdate，得 %d: %v", len(frames), frames)
		}
		// 规范 §6.2：首帧 task（当时状态），产物帧随后，终态由 statusUpdate 表达、流随之关闭
		first := asMap(t, frames[0]["task"])
		taskID, _ := first["id"].(string)
		if statusOf(t, first)["state"] != "TASK_STATE_WORKING" || first["artifacts"] != nil {
			t.Fatalf("首帧应为 working 态任务: %v", first)
		}
		// 过程快照两条＋终稿一条：终稿恒发（lastChunk=true），恰与最后一条过程快照同文时重复一帧
		for i, want := range []struct {
			text string
			last bool
		}{{"部分", false}, {"部分答复完整", false}, {"部分答复完整", true}} {
			up := asMap(t, frames[1+i]["artifactUpdate"])
			if up["taskId"] != taskID || up["contextId"] != first["contextId"] {
				t.Fatalf("产物帧应带 taskId 与 contextId: %v", up)
			}
			if up["append"] != false || up["lastChunk"] != want.last {
				t.Fatalf("过程快照是整份替换；终稿才是末块: %v", up)
			}
			art := asMap(t, up["artifact"])
			if art["artifactId"] == "" || textOf(t, art) != want.text {
				t.Fatalf("产物帧内容不符: %v", up)
			}
		}
		upd := asMap(t, frames[4]["statusUpdate"])
		if upd["taskId"] != taskID || statusOf(t, upd)["state"] != "TASK_STATE_COMPLETED" {
			t.Fatalf("末帧应为 completed 状态帧: %v", frames[4])
		}
		if row, _ := svc.Store.GetA2ATask(taskID); row == nil || row.State != "completed" {
			t.Fatalf("终态应写穿落库: %+v", row)
		}
	})
	t.Run("input-required", func(t *testing.T) {
		svc, db, agent := newV10Fixture(t, nil)
		svc.RunStreamFunc = func(_ context.Context, conv *store.Conversation, _ *store.Agent, _, _ string, _ func(string)) (string, error) {
			_ = db.SetConversationInterruptState(conv.ID, `{"kind":"ask_human","question":"请选择语言"}`, "ask_human")
			return "", nil
		}
		frames := parseSSEEvents(t, rawRPC(svc, agent.ID, v10StreamBody("流式追问"), Version10, "").Body.String())
		if len(frames) != 2 {
			t.Fatalf("挂起态应是 task＋statusUpdate 两帧（没有产物帧）: %v", frames)
		}
		st := statusOf(t, asMap(t, frames[1]["statusUpdate"]))
		if st["state"] != "TASK_STATE_INPUT_REQUIRED" || textOf(t, asMap(t, st["message"])) != "请选择语言" {
			t.Fatalf("挂起态的问题应随状态帧外发: %v", frames[1])
		}
	})
}
