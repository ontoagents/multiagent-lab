package a2a

// REQ-659-ae9c/M467-ae9c：A2A 客户端的版本感知单测——按卡片选接口、两版线格式同一读法、
// 对 1.0 对端的线级黄金样例（方法名／版本头／消息形态）、仓库自带服务端的双版本回环。

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// v10CardJSON 规范 §8.3.2 形态的 1.0 卡片：supportedInterfaces 有序（首项优先），接口可带 tenant；
// __URL__ 处替换成对端地址。
const v10PeerURL = "https://peer.example/a2a"

func v10Card() string { return strings.ReplaceAll(v10CardJSON, "__URL__", v10PeerURL) }

const v10CardJSON = `{"name":"一零对端","description":"v1.0 对端","supportedInterfaces":[{"url":"__URL__","protocolBinding":"JSONRPC","protocolVersion":"1.0","tenant":"acme"},{"url":"https://peer.example/a2a","protocolBinding":"JSONRPC","protocolVersion":"0.3"}],"capabilities":{"streaming":true},"skills":[{"id":"s1","name":"一零技能"}]}`

// v10TaskJSON 规范 §5.1 形态的 1.0 任务（挂起态：状态枚举名、status.message、history 的 ROLE_*）。
const v10TaskJSON = `{"id":"task-1","contextId":"ctx-v10","status":{"state":"TASK_STATE_INPUT_REQUIRED","timestamp":"2026-12-12T08:30:00.123Z","message":{"role":"ROLE_AGENT","messageId":"m-a","contextId":"ctx-v10","taskId":"task-1","parts":[{"text":"请提供目标语言"}]}},"history":[{"messageId":"m-u","role":"ROLE_USER","contextId":"ctx-v10","taskId":"task-1","parts":[{"text":"问题"}]}]}`

// v03TaskJSON 同一任务的 0.3 形态（kebab-case 状态、kind 判别字段）。
const v03TaskJSON = `{"id":"task-1","contextId":"ctx-v10","kind":"task","status":{"state":"input-required","message":{"role":"agent","parts":[{"kind":"text","text":"请提供目标语言"}]}},"history":[{"role":"user","parts":[{"kind":"text","text":"问题"}]}]}`

// v10DoneTaskJSON 1.0 的终态任务（产物带 artifactId）。
const v10DoneTaskJSON = `{"id":"task-1","contextId":"ctx-v10","status":{"state":"TASK_STATE_COMPLETED","timestamp":"2026-12-12T08:30:00.123Z"},"artifacts":[{"artifactId":"art-1","parts":[{"text":"一零产出"}]}],"history":[{"messageId":"m-u","role":"ROLE_USER","taskId":"task-1","parts":[{"text":"问题"}]},{"messageId":"m-a","role":"ROLE_AGENT","taskId":"task-1","parts":[{"text":"一零产出"}]}]}`

// v10StreamFrames 规范 §6.2 的流：首帧 task → artifactUpdate（append）→ artifactUpdate（lastChunk）→ statusUpdate。
const v10StreamFrames = `data: {"jsonrpc":"2.0","id":__ID__,"result":{"task":{"id":"task-2","contextId":"ctx-v10","status":{"state":"TASK_STATE_WORKING","timestamp":"2026-12-12T08:30:00.100Z"}}}}

data: {"jsonrpc":"2.0","id":__ID__,"result":{"artifactUpdate":{"taskId":"task-2","contextId":"ctx-v10","artifact":{"artifactId":"art-2","parts":[{"text":"你好"}]},"append":true,"lastChunk":false}}}

data: {"jsonrpc":"2.0","id":__ID__,"result":{"artifactUpdate":{"taskId":"task-2","contextId":"ctx-v10","artifact":{"artifactId":"art-2","parts":[{"text":"，世界"}]},"append":true,"lastChunk":true}}}

data: {"jsonrpc":"2.0","id":__ID__,"result":{"statusUpdate":{"taskId":"task-2","contextId":"ctx-v10","status":{"state":"TASK_STATE_COMPLETED","timestamp":"2026-12-12T08:30:01.000Z"}}}}

`

// v03StreamFrames 0.3 的流：每条 data 行是一个任务快照。
const v03StreamFrames = `data: {"jsonrpc":"2.0","id":1,"result":{"id":"task-o","contextId":"ctx-o","kind":"task","status":{"state":"working","timestamp":"now"}}}

data: {"jsonrpc":"2.0","id":1,"result":{"id":"task-o","contextId":"ctx-o","kind":"task","status":{"state":"completed","timestamp":"now"},"artifacts":[{"taskId":"task-o","parts":[{"kind":"text","text":"旧线流式产出"}]}]}}

`

// v03WorkingTaskJSON / v03DoneTaskJSON 0.3 的 working 态与终态任务。
const (
	v03WorkingTaskJSON = `{"id":"task-o","contextId":"ctx-o","kind":"task","status":{"state":"working","timestamp":"now"}}`
	v03DoneTaskJSON    = `{"id":"task-o","contextId":"ctx-o","kind":"task","status":{"state":"completed","timestamp":"now"},"artifacts":[{"taskId":"task-o","parts":[{"kind":"text","text":"旧线产出"}]}]}`
)

func TestSelectInterface(t *testing.T) {
	cases := []struct {
		name, card, endpoint, version, tenant string
		ok                                    bool
	}{
		{"首个受支持的接口优先", v10Card(), v10PeerURL, "1.0", "acme", true},
		{"只有 0.3", `{"name":"x","supportedInterfaces":[{"url":"https://a/v0","protocolBinding":"JSONRPC","protocolVersion":"0.3"}]}`,
			"https://a/v0", "0.3", "", true},
		{"补丁号归一到主次两段", `{"name":"x","supportedInterfaces":[{"url":"https://a/v1","protocolBinding":"JSONRPC","protocolVersion":"1.0.1"}]}`,
			"https://a/v1", "1.0", "", true},
		{"跳过不支持的绑定", `{"name":"x","supportedInterfaces":[{"url":"https://a/g","protocolBinding":"GRPC","protocolVersion":"1.0"},{"url":"https://a/j","protocolBinding":"JSONRPC","protocolVersion":"1.0"}]}`,
			"https://a/j", "1.0", "", true},
		{"只有不支持的绑定则选不出", `{"name":"x","supportedInterfaces":[{"url":"https://a/g","protocolBinding":"GRPC","protocolVersion":"1.0"}]}`,
			"", "", "", false},
		{"接口没给地址回落旧字段", `{"name":"x","url":"https://a/legacy","supportedInterfaces":[{"protocolBinding":"JSONRPC","protocolVersion":"1.0"}]}`,
			"https://a/legacy", "1.0", "", true},
		{"旧卡片按 0.3", `{"name":"x","url":"https://a/legacy","preferredTransport":"JSONRPC","protocolVersion":"0.3"}`,
			"https://a/legacy", "0.3", "", true},
		{"旧卡片错标 1.0 仍按 0.3", `{"name":"x","url":"https://a/legacy","protocolVersion":"1.0"}`,
			"https://a/legacy", "0.3", "", true},
		{"空卡片选不出", `{"name":"x"}`, "", "", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var card AgentCard
			if err := json.Unmarshal([]byte(c.card), &card); err != nil {
				t.Fatal(err)
			}
			it, ok := card.SelectInterface()
			if ok != c.ok {
				t.Fatalf("可选=%v，期望 %v（%+v）", ok, c.ok, it)
			}
			if !ok {
				return
			}
			if it.URL != c.endpoint || it.ProtocolVersion != c.version || it.Tenant != c.tenant {
				t.Fatalf("接口不符: %+v", it)
			}
		})
	}
}

func TestNegotiate(t *testing.T) {
	cases := []struct {
		name, card, fallback, endpoint, version, tenant string
		incompatible, foreign                           bool
	}{
		{"没有卡片回落配置端点", "", "http://cfg", "http://cfg", Version03, "", false, false},
		{"卡片不是 JSON 回落且不算不兼容", "not json", "http://cfg", "http://cfg", Version03, "", false, false},
		{"1.0 卡片用卡片端点与 tenant", v10Card(), "https://peer.example/configured", v10PeerURL, Version10, "acme", false, false},
		{"卡片声明了接口但没有受支持的", `{"name":"x","supportedInterfaces":[{"url":"https://a/g","protocolBinding":"GRPC","protocolVersion":"1.0"}]}`,
			"http://cfg", "http://cfg", Version03, "", true, false},
		{"旧卡片按 0.3 加配置端点", `{"name":"x","url":"https://a/legacy","protocolVersion":"1.0"}`, "http://cfg",
			"http://cfg", Version03, "", false, false},
		// 同源闸：认证头是配给配置端点的，卡片把接口指向别处时不跟
		{"接口指向别的主机不采用", `{"name":"x","supportedInterfaces":[{"url":"https://evil.example/a2a","protocolBinding":"JSONRPC","protocolVersion":"1.0"}]}`,
			"https://peer.example/configured", "https://peer.example/configured", Version10, "", false, true},
		{"接口换了协议或端口也算不同源", `{"name":"x","supportedInterfaces":[{"url":"http://peer.example/a2a","protocolBinding":"JSONRPC","protocolVersion":"1.0"}]}`,
			"https://peer.example:8443/configured", "https://peer.example:8443/configured", Version10, "", false, true},
		{"同源只差路径照用卡片端点", `{"name":"x","supportedInterfaces":[{"url":"https://Peer.example:8443/a2a","protocolBinding":"JSONRPC","protocolVersion":"1.0"}]}`,
			"https://peer.example:8443/registered", "https://Peer.example:8443/a2a", Version10, "", false, false},
		{"没有配置端点时只能用卡片端点", `{"name":"x","supportedInterfaces":[{"url":"https://a/a2a","protocolBinding":"JSONRPC","protocolVersion":"1.0"}]}`,
			"", "https://a/a2a", Version10, "", false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			n, incompatible := Negotiate(c.card, c.fallback)
			if incompatible != c.incompatible || n.Endpoint != c.endpoint || n.Version != c.version ||
				n.Tenant != c.tenant || n.Foreign != c.foreign {
				t.Fatalf("协商结果不符: %+v incompatible=%v", n, incompatible)
			}
		})
	}
}

func decodeOne(t *testing.T, raw string) (*RemoteTask, string) {
	t.Helper()
	rt, kind, err := decodeResult(json.RawMessage(raw))
	if err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	return rt, kind
}

func TestDecodeResultBothWires(t *testing.T) {
	// 规范 v1.0 形态的任务与同一任务的 0.3 形态 → 同一个 RemoteTask
	rt10, kind := decodeOne(t, v10TaskJSON)
	rt03, _ := decodeOne(t, v03TaskJSON)
	if kind != "task" || rt10.State != "input-required" || rt10.ErrorText != "请提供目标语言" {
		t.Fatalf("1.0 任务解码不符: %+v", rt10)
	}
	wantHistory := []HistoryMessage{{Role: "user", Text: "问题"}}
	if !reflect.DeepEqual(rt10.History, wantHistory) || !reflect.DeepEqual(rt10, rt03) {
		t.Fatalf("两版线格式应解码成同一结果:\n1.0 %+v\n0.3 %+v", rt10, rt03)
	}
	// 枚举名归一：TASK_STATE_INPUT_REQUIRED → input-required
	if rt03.State != "input-required" {
		t.Fatalf("状态应归一为 kebab-case: %q", rt03.State)
	}

	// SendMessage 的两种应答：{task} 包装、{message}（智能体直接回消息）
	rt, kind := decodeOne(t, `{"task":`+v10TaskJSON+`}`)
	if kind != "task" || rt.ID != "task-1" || rt.State != "input-required" {
		t.Fatalf("{task} 包装解码不符: %+v", rt)
	}
	rt, kind = decodeOne(t, `{"message":{"role":"ROLE_AGENT","messageId":"m","parts":[{"text":"直接回复"}]}}`)
	if kind != "message" || rt.State != "completed" || rt.ArtifactText != "直接回复" {
		t.Fatalf("{message} 包装解码不符: %+v", rt)
	}

	// 流式帧：规范正文与 proto 的 statusUpdate／artifactUpdate，迁移说明里的旧名 taskStatusUpdate／
	// taskArtifactUpdate 也认
	for _, name := range []string{"statusUpdate", "taskStatusUpdate"} {
		rt, kind = decodeOne(t, `{"`+name+`":{"taskId":"task-2","contextId":"ctx-v10","status":{"state":"TASK_STATE_INPUT_REQUIRED","message":{"role":"ROLE_AGENT","parts":[{"text":"请选择语言"}]}}}}`)
		if kind != "status" || rt.ID != "task-2" || rt.ContextID != "ctx-v10" || rt.State != "input-required" || rt.ErrorText != "请选择语言" {
			t.Fatalf("%s 解码不符: %+v", name, rt)
		}
	}
	for _, name := range []string{"artifactUpdate", "taskArtifactUpdate"} {
		rt, kind = decodeOne(t, `{"`+name+`":{"taskId":"task-2","contextId":"ctx-v10","artifact":{"artifactId":"a","parts":[{"text":"增量"}]},"append":true}}`)
		if kind != "artifact" || rt.ID != "task-2" || rt.ArtifactText != "增量" || !rt.Append {
			t.Fatalf("%s 解码不符: %+v", name, rt)
		}
	}
	// 0.3 的 kind 判别字段照旧认；非文本 Part 不取
	rt, kind = decodeOne(t, `{"id":"t","kind":"task","status":{"state":"completed"},"artifacts":[{"parts":[{"kind":"data","data":{}},{"kind":"text","text":"旧线产物"}]}]}`)
	if kind != "task" || rt.ArtifactText != "旧线产物" {
		t.Fatalf("0.3 产物解码不符: %+v", rt)
	}
}

// wireCall 一次到达对端桩的请求（线级断言用）；卡片请求记作 AGENT_CARD。
type wireCall struct {
	Method  string
	Version string
	Accept  string
	Body    map[string]any
}

// peerStub 可编程的对端桩：卡片固定，逐请求记录线级形态，按方法回写好的应答。
type peerStub struct {
	srv    *httptest.Server
	card   string
	mu     sync.Mutex
	calls  []wireCall
	handle func(w http.ResponseWriter, c wireCall)
}

func newPeerStub(t *testing.T, handle func(w http.ResponseWriter, c wireCall)) *peerStub {
	p := &peerStub{handle: handle}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			p.record(wireCall{Method: "AGENT_CARD", Version: r.Header.Get("A2A-Version")})
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(p.cardOf()))
			return
		}
		c := wireCall{Version: r.Header.Get("A2A-Version"), Accept: r.Header.Get("Accept")}
		_ = json.NewDecoder(r.Body).Decode(&c.Body)
		c.Method, _ = c.Body["method"].(string)
		p.record(c)
		p.handle(w, c)
	}))
	t.Cleanup(p.srv.Close)
	return p
}

// setCard 设卡片原文（须在首个请求前调用）。
func (p *peerStub) setCard(card string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.card = card
}

func (p *peerStub) cardOf() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.card
}

func (p *peerStub) record(c wireCall) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, c)
}

func (p *peerStub) recorded() []wireCall {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]wireCall(nil), p.calls...)
}

func writeRPC(w http.ResponseWriter, id any, result any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func writeSSE(w http.ResponseWriter, frames string) {
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = w.Write([]byte(frames))
}

// paramsOf 请求 params 里的对象字段。
func paramsOf(t *testing.T, c wireCall, key string) map[string]any {
	t.Helper()
	m, ok := c.Body["params"].(map[string]any)
	if !ok {
		t.Fatalf("请求缺 params: %v", c.Body)
	}
	if key == "" {
		return m
	}
	return asMap(t, m[key])
}

// TestClientV10WireAgainstGoldenPeer 对端是规范形态的 1.0 服务：客户端按卡片选 1.0，每个请求带版本头、
// 用 PascalCase 方法名、消息无 kind 判别字段；1.0 的应答形态（{task} 包装、流式帧）都读成同一个任务。
func TestClientV10WireAgainstGoldenPeer(t *testing.T) {
	p := newPeerStub(t, func(w http.ResponseWriter, c wireCall) {
		switch c.Method {
		case "SendMessage":
			writeRPC(w, c.Body["id"], map[string]any{"task": json.RawMessage(v10DoneTaskJSON)})
		case "GetTask":
			writeRPC(w, c.Body["id"], json.RawMessage(v10DoneTaskJSON))
		case "CancelTask":
			writeRPC(w, c.Body["id"], json.RawMessage(`{"id":"task-1","contextId":"ctx-v10","status":{"state":"TASK_STATE_CANCELED"}}`))
		case "SendStreamingMessage":
			writeSSE(w, strings.ReplaceAll(v10StreamFrames, "__ID__", fmt.Sprint(c.Body["id"])))
		default:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": c.Body["id"],
				"error": map[string]any{"code": -32601, "message": "Method not found"}})
		}
	})
	p.setCard(strings.ReplaceAll(v10CardJSON, "__URL__", p.srv.URL))
	n, incompatible := Negotiate(p.cardOf(), p.srv.URL+"/registered")
	if incompatible || n.Foreign || n.Version != Version10 || n.Endpoint != p.srv.URL {
		t.Fatalf("协商不符: %+v incompatible=%v", n, incompatible)
	}
	cli := NewClient(n, map[string]string{"Authorization": "Bearer t0k"})
	ctx := context.Background()

	// 发送：1.0 对端缺省阻塞，应答即终态
	rt, err := cli.Send(ctx, "一零任务")
	if err != nil {
		t.Fatal(err)
	}
	if rt.State != "completed" || rt.ID != "task-1" || rt.ContextID != "ctx-v10" || rt.ArtifactText != "一零产出" {
		t.Fatalf("发送结果不符: %+v", rt)
	}
	if len(rt.History) != 2 || rt.History[0].Role != "user" || rt.History[1].Role != "agent" || rt.History[1].Text != "一零产出" {
		t.Fatalf("任务历史不符: %+v", rt.History)
	}
	if err := cli.CancelTask(ctx, rt.ID); err != nil {
		t.Fatalf("取消: %v", err)
	}

	// 流式：task → artifactUpdate（append）→ artifactUpdate（lastChunk）→ statusUpdate 合并成一个任务
	var events []RemoteTask
	rt, err = cli.SendStream(ctx, "流式任务", func(u *RemoteTask) { events = append(events, *u) })
	if err != nil {
		t.Fatal(err)
	}
	if rt.State != "completed" || rt.ID != "task-2" || rt.ContextID != "ctx-v10" || rt.ArtifactText != "你好，世界" {
		t.Fatalf("流式合并结果不符: %+v", rt)
	}
	want := []string{"", "你好", "你好，世界", "你好，世界"}
	if len(events) != len(want) {
		t.Fatalf("流式快照应有 %d 条，得 %d", len(want), len(events))
	}
	for i, w := range want {
		if events[i].ArtifactText != w {
			t.Fatalf("第 %d 条快照产物应为 %q: %+v", i, w, events[i])
		}
	}

	// 线级形态
	calls := p.recorded()
	if len(calls) != 3 {
		t.Fatalf("应有发送、取消、流式三次调用: %+v", calls)
	}
	wantMethods := []string{"SendMessage", "CancelTask", "SendStreamingMessage"}
	for i, c := range calls {
		if c.Method != wantMethods[i] || c.Version != Version10 {
			t.Fatalf("第 %d 次调用应为 %s＋%s 版本头: %+v", i, wantMethods[i], Version10, c)
		}
		if c.Method == "CancelTask" {
			continue // 不带 message
		}
		if c.Method == "SendStreamingMessage" && !strings.Contains(c.Accept, "text/event-stream") {
			t.Fatalf("流式请求应声明接受 SSE: %+v", c)
		}
		if got := paramsOf(t, c, "")["tenant"]; got != "acme" {
			t.Fatalf("卡片接口声明的 tenant 应随请求带上: %v", got)
		}
		msg := paramsOf(t, c, "message")
		if msg["role"] != "ROLE_USER" || msg["messageId"] == "" {
			t.Fatalf("1.0 消息形态不符: %v", msg)
		}
		part := asMap(t, asArr(t, msg["parts"])[0])
		if _, has := msg["kind"]; has {
			t.Fatalf("1.0 消息不应带 kind: %v", msg)
		}
		if _, has := part["kind"]; has || part["text"] == "" {
			t.Fatalf("1.0 Part 不应带 kind: %v", part)
		}
	}
}

// TestLegacyEntryPointsSendV03 不带卡片信息的便捷入口按 0.3 说话，且显式带 A2A-Version: 0.3；
// 拉卡片时声明本平台支持的最高版本。
func TestLegacyEntryPointsSendV03(t *testing.T) {
	p := newPeerStub(t, func(w http.ResponseWriter, c wireCall) {
		switch c.Method {
		case "message/send":
			writeRPC(w, c.Body["id"], json.RawMessage(v03WorkingTaskJSON))
		case "tasks/get":
			writeRPC(w, c.Body["id"], json.RawMessage(v03DoneTaskJSON))
		case "tasks/cancel":
			writeRPC(w, c.Body["id"], json.RawMessage(`{"id":"task-o","contextId":"ctx-o","kind":"task","status":{"state":"canceled"}}`))
		case "message/stream":
			writeSSE(w, v03StreamFrames)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	p.setCard(`{"name":"旧对端","url":"legacy","protocolVersion":"0.3"}`)
	ctx := context.Background()
	rt, err := Send(ctx, p.srv.URL, nil, "旧任务")
	if err != nil || rt.State != "working" {
		t.Fatalf("0.3 发送应立即回 working: %+v err=%v", rt, err)
	}
	if final, err := AwaitTerminal(ctx, p.srv.URL, nil, rt.ID, time.Millisecond); err != nil || final.ArtifactText != "旧线产出" {
		t.Fatalf("轮询至终态不符: %+v err=%v", final, err)
	}
	if err := CancelTask(ctx, p.srv.URL, nil, rt.ID); err != nil {
		t.Fatalf("取消: %v", err)
	}
	if rt, err := SendStream(ctx, p.srv.URL, nil, "流式旧任务", nil); err != nil || rt.ArtifactText != "旧线流式产出" {
		t.Fatalf("0.3 流式不符: %+v err=%v", rt, err)
	}
	card, _, err := FetchAgentCard(ctx, p.srv.URL, nil, time.Second)
	if err != nil || card.Name != "旧对端" {
		t.Fatalf("拉卡片: %+v err=%v", card, err)
	}
	calls := p.recorded()
	want := []struct{ method, version string }{
		{"message/send", Version03}, {"tasks/get", Version03}, {"tasks/cancel", Version03},
		{"message/stream", Version03}, {"AGENT_CARD", Version10}, // 拉卡片声明本平台支持的最新版本
	}
	if len(calls) != len(want) {
		t.Fatalf("调用次数不符: %+v", calls)
	}
	for i, w := range want {
		if calls[i].Method != w.method || calls[i].Version != w.version {
			t.Fatalf("第 %d 次调用应为 %s＋%s: %+v", i, w.method, w.version, calls[i])
		}
	}
	msg := paramsOf(t, calls[0], "message")
	if msg["role"] != "user" || msg["kind"] != "message" {
		t.Fatalf("0.3 消息应带 kind 判别字段与 kebab-case 角色: %v", msg)
	}
	if part := asMap(t, asArr(t, msg["parts"])[0]); part["kind"] != "text" || part["text"] != "旧任务" {
		t.Fatalf("0.3 Part 形态不符: %v", part)
	}
}

// startLoopback 把仓库自带的服务端挂到测试 HTTP 服务上，返回 JSON-RPC 端点。
func startLoopback(t *testing.T, svc *Service, agent *store.Agent) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/a2a/agents/{id}/.well-known/agent-card.json", func(w http.ResponseWriter, r *http.Request) {
		svc.HandleCard(w, r, r.PathValue("id"))
	})
	mux.HandleFunc("POST /api/a2a/agents/{id}", func(w http.ResponseWriter, r *http.Request) {
		svc.HandleRPC(w, r, r.PathValue("id"))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL + "/api/a2a/agents/" + agent.ID
}

// TestLoopbackBothVersions 仓库自带的服务端×客户端双版本回环：卡片协商出 1.0；0.3 客户端打同一端点
// 照旧可用；同一任务两版读法一致。
func TestLoopbackBothVersions(t *testing.T) {
	svc, _, agent := newV10Fixture(t, func(_ context.Context, _ *store.Conversation, _ *store.Agent, _ string, input string) (string, error) {
		return "回环结果：" + input, nil
	})
	endpoint := startLoopback(t, svc, agent)
	ctx := context.Background()

	// 按卡片协商：服务端广告 1.0 优先，两个版本同一端点
	_, raw, err := FetchAgentCard(ctx, endpoint, nil, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	n, incompatible := Negotiate(string(raw), "")
	if incompatible || n.Version != Version10 || n.Endpoint != svc.BaseURL+"/api/a2a/agents/"+agent.ID {
		t.Fatalf("卡片协商不符: %+v incompatible=%v", n, incompatible)
	}

	// 1.0：缺省阻塞，发送应答即终态
	cli := NewClient(Negotiated{Endpoint: endpoint, Version: n.Version}, nil)
	rt, err := cli.Send(ctx, "你好")
	if err != nil {
		t.Fatal(err)
	}
	if rt.State != "completed" || rt.ArtifactText != "回环结果：你好" {
		t.Fatalf("1.0 发送不符: %+v", rt)
	}
	if len(rt.History) != 2 || rt.History[0].Role != "user" || rt.History[0].Text != "你好" || rt.History[1].Role != "agent" {
		t.Fatalf("1.0 任务历史不符: %+v", rt.History)
	}
	// 流式：task → artifactUpdate（终稿）→ statusUpdate
	events := 0
	rt, err = cli.SendStream(ctx, "流一下", func(*RemoteTask) { events++ })
	if err != nil || rt.State != "completed" || rt.ArtifactText != "回环结果：流一下" || events != 3 {
		t.Fatalf("1.0 流式不符: %+v err=%v events=%d", rt, err, events)
	}

	// 0.3 客户端打同一端点：立即回 working，轮询至终态
	old := NewClient(Negotiated{Endpoint: endpoint, Version: Version03}, nil)
	rt, err = old.Send(ctx, "旧客户端")
	if err != nil {
		t.Fatal(err)
	}
	if rt.State == "working" {
		if rt, err = old.AwaitTerminal(ctx, rt.ID, 10*time.Millisecond); err != nil {
			t.Fatal(err)
		}
	}
	if rt.State != "completed" || rt.ArtifactText != "回环结果：旧客户端" {
		t.Fatalf("0.3 发送不符: %+v", rt)
	}
	// 同一任务两版读法一致
	g10, err := cli.TasksGet(ctx, rt.ID)
	if err != nil {
		t.Fatal(err)
	}
	g03, err := old.TasksGet(ctx, rt.ID)
	if err != nil {
		t.Fatal(err)
	}
	if g10.State != "completed" || g03.State != "completed" || g10.ArtifactText != g03.ArtifactText ||
		len(g10.History) != 2 || len(g03.History) != 2 || g10.History[0].Role != g03.History[0].Role {
		t.Fatalf("同一任务两版读法应一致:\n1.0 %+v\n0.3 %+v", g10, g03)
	}
}

// TestLoopbackV10Cancel 1.0 回环的取消：流式首帧拿到任务 id 后取消，流以 canceled 状态帧收尾；
// 终态再取消，对端按 TaskNotCancelable 回，客户端转译为错误。
func TestLoopbackV10Cancel(t *testing.T) {
	runCtx, stopRun := context.WithCancel(context.Background())
	defer stopRun()
	svc, _, agent := newV10Fixture(t, func(context.Context, *store.Conversation, *store.Agent, string, string) (string, error) {
		<-runCtx.Done() // 生产里 chat.Stop 取消的是运行自身的 ctx
		return "", runCtx.Err()
	})
	svc.Stop = func(string) bool { stopRun(); return true }
	endpoint := startLoopback(t, svc, agent)
	cli := NewClient(Negotiated{Endpoint: endpoint, Version: Version10}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var cancelErr error
	var cancelSent bool
	rt, err := cli.SendStream(ctx, "慢任务", func(u *RemoteTask) {
		if !cancelSent {
			cancelSent = true
			cancelErr = cli.CancelTask(ctx, u.ID)
		}
	})
	if err != nil || cancelErr != nil {
		t.Fatalf("流式取消: err=%v cancelErr=%v", err, cancelErr)
	}
	if rt.State != "canceled" {
		t.Fatalf("流应以 canceled 状态收尾: %+v", rt)
	}
	if err := cli.CancelTask(ctx, rt.ID); err == nil || !strings.Contains(err.Error(), "-32002") {
		t.Fatalf("终态再取消应报 TaskNotCancelable: %v", err)
	}
}

// TestSendImmediate 立即返回的发送：1.0 带 returnImmediately（先拿任务 id，之后轮询、弃单可取消）；
// 0.3 的请求不带 configuration。缺省的 Send 两版都不带 configuration（1.0 对端缺省阻塞）。
func TestSendImmediate(t *testing.T) {
	for _, v := range []struct {
		version, method, working string
		withConfig               bool
	}{
		{Version10, "SendMessage", `{"id":"task-i","contextId":"ctx-i","status":{"state":"TASK_STATE_WORKING"}}`, true},
		{Version03, "message/send", v03WorkingTaskJSON, false},
	} {
		t.Run(v.version, func(t *testing.T) {
			var polls atomic.Int32
			p := newPeerStub(t, func(w http.ResponseWriter, c wireCall) {
				switch c.Method {
				case "SendMessage", "message/send":
					writeRPC(w, c.Body["id"], map[string]any{"task": json.RawMessage(v.working)})
				case "GetTask", "tasks/get":
					if polls.Add(1) >= 2 {
						writeRPC(w, c.Body["id"], json.RawMessage(v10DoneTaskJSON))
						return
					}
					writeRPC(w, c.Body["id"], map[string]any{"task": json.RawMessage(v.working)})
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			})
			cli := NewClient(Negotiated{Endpoint: p.srv.URL, Version: v.version}, nil)
			rt, err := cli.SendImmediate(context.Background(), "快回")
			if err != nil || rt.State != "working" {
				t.Fatalf("立即返回的发送应回 working 任务: %+v err=%v", rt, err)
			}
			final, err := cli.AwaitTerminal(context.Background(), rt.ID, time.Millisecond)
			if err != nil || final.State != "completed" {
				t.Fatalf("轮询应至终态: %+v err=%v", final, err)
			}
			if _, err := cli.Send(context.Background(), "缺省发送"); err != nil {
				t.Fatal(err)
			}
			calls := p.recorded()
			if len(calls) != 4 || calls[0].Method != v.method || calls[3].Method != v.method {
				t.Fatalf("调用序列不符: %+v", calls)
			}
			_, immediate := paramsOf(t, calls[0], "")["configuration"]
			_, blocked := paramsOf(t, calls[3], "")["configuration"]
			if immediate != v.withConfig || blocked {
				t.Fatalf("只有立即返回的 1.0 请求应带 configuration: %+v", calls)
			}
		})
	}
}
