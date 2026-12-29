package chat

// REQ-659/M467：外部 A2A 成员的版本感知——装配期按对端卡片协商（端点／版本／tenant；不支持与
// 不同源的告警）、委派按 1.0 说话（PascalCase 方法名＋A2A-Version 头＋无 kind 的消息）、
// 非流式委派「立即拿任务 id＋轮询」使弃单时取消得了远端任务、流式后的 history 补取、成员画像版本标签。

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	einotool "github.com/cloudwego/eino/components/tool"

	"github.com/ontoagents/ontoagents/backend/internal/a2a"
	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// v10Call 一次到达 1.0 对端桩的请求（线级断言用）。
type v10Call struct {
	method, version, role, kind, partKind, text, messageID, tenant string
	returnImmediately                                              bool
}

// v10Peer 规范形态的 1.0 对端桩：SendMessage 按 returnImmediately 回 working，否则回终态；hold 模式下
// GetTask 一直回 working，CancelTask 之后转 canceled。
type v10Peer struct {
	srv      *httptest.Server
	hold     bool
	mu       sync.Mutex
	calls    []v10Call
	canceled bool
}

// v10TaskJSON 1.0 对端的任务原文（state 为 1.0 枚举名；终态带产物与 history）。
func v10TaskJSON(state string) string {
	task := map[string]any{"id": "t-10", "contextId": "c-10", "status": map[string]any{"state": state}}
	if state == "TASK_STATE_COMPLETED" {
		task["artifacts"] = []map[string]any{{"artifactId": "a-10", "parts": []map[string]any{{"text": "一零对端产出"}}}}
		task["history"] = []map[string]any{{"role": "ROLE_AGENT", "parts": []map[string]any{{"text": "一零对端产出"}}}}
	}
	b, _ := json.Marshal(task)
	return string(b)
}

func newV10Peer(t *testing.T, hold bool) *v10Peer {
	p := &v10Peer{hold: hold}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     any             `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		var in struct {
			Tenant  string `json:"tenant"`
			Message struct {
				Role      string `json:"role"`
				Kind      string `json:"kind"`
				MessageID string `json:"messageId"`
				Parts     []struct {
					Kind string `json:"kind"`
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"message"`
			Configuration struct {
				ReturnImmediately bool `json:"returnImmediately"`
			} `json:"configuration"`
		}
		_ = json.Unmarshal(req.Params, &in)
		c := v10Call{method: req.Method, version: r.Header.Get("A2A-Version"), tenant: in.Tenant,
			role: in.Message.Role, kind: in.Message.Kind, messageID: in.Message.MessageID,
			returnImmediately: in.Configuration.ReturnImmediately}
		if len(in.Message.Parts) > 0 {
			c.partKind, c.text = in.Message.Parts[0].Kind, in.Message.Parts[0].Text
		}
		p.mu.Lock()
		p.calls = append(p.calls, c)
		canceled := p.canceled
		p.mu.Unlock()

		reply := func(result any) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
		}
		switch req.Method {
		case "SendMessage":
			if in.Configuration.ReturnImmediately {
				reply(map[string]any{"task": json.RawMessage(v10TaskJSON("TASK_STATE_WORKING"))})
			} else {
				reply(map[string]any{"task": json.RawMessage(v10TaskJSON("TASK_STATE_COMPLETED"))})
			}
		case "GetTask":
			switch {
			case canceled:
				reply(json.RawMessage(v10TaskJSON("TASK_STATE_CANCELED")))
			case p.hold:
				reply(json.RawMessage(v10TaskJSON("TASK_STATE_WORKING")))
			default:
				reply(json.RawMessage(v10TaskJSON("TASK_STATE_COMPLETED")))
			}
		case "CancelTask":
			p.mu.Lock()
			p.canceled = true
			p.mu.Unlock()
			reply(json.RawMessage(v10TaskJSON("TASK_STATE_CANCELED")))
		case "SendStreamingMessage":
			// 1.0 的流只回帧、不回整份任务：task → artifactUpdate → statusUpdate
			w.Header().Set("Content-Type", "text/event-stream")
			for _, frame := range []string{
				`{"task":` + v10TaskJSON("TASK_STATE_WORKING") + `}`,
				`{"artifactUpdate":{"taskId":"t-10","contextId":"c-10","artifact":{"artifactId":"a-10","parts":[{"text":"一零对端产出"}]},"append":false,"lastChunk":true}}`,
				`{"statusUpdate":{"taskId":"t-10","contextId":"c-10","status":{"state":"TASK_STATE_COMPLETED"}}}`,
			} {
				_, _ = fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":%s}\n\n", frame)
				w.(http.Flusher).Flush()
			}
		default:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID,
				"error": map[string]any{"code": -32601, "message": "Method not found"}})
		}
	}))
	t.Cleanup(p.srv.Close)
	return p
}

func (p *v10Peer) recorded() []v10Call {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]v10Call(nil), p.calls...)
}

func auditSummaries(evts *[]capturedEvent, protoEvent string) []string {
	var out []string
	for _, e := range *evts {
		if e.typ == "external.audit" && e.data["proto_event"] == protoEvent {
			s, _ := e.data["summary"].(string)
			out = append(out, s)
		}
	}
	return out
}

// 非流式委派：立即拿任务 id（returnImmediately）→ GetTask 轮询至终态；线上是 1.0 的形态。
func TestA2AMemberV10ImmediateAndPoll(t *testing.T) {
	p := newV10Peer(t, false)
	ctx, evts := withSink(context.Background())
	bt, err := newA2AMemberTool(a2aMemberDeps{Name: "一零成员", Endpoint: p.srv.URL, Version: a2a.Version10, Tenant: "acme", PollSec: 0.002})
	if err != nil {
		t.Fatal(err)
	}
	out, err := bt.(einotool.InvokableTool).InvokableRun(ctx, `{"request":"审查"}`)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out) != "一零对端产出" {
		t.Fatalf("成员结果应为对端产物: %s", out)
	}
	calls := p.recorded()
	if len(calls) != 2 || calls[0].method != "SendMessage" || calls[1].method != "GetTask" {
		t.Fatalf("应为 SendMessage＋GetTask 两次调用: %+v", calls)
	}
	for _, c := range calls {
		if c.version != "1.0" {
			t.Fatalf("每个请求都应带 A2A-Version: 1.0 头: %+v", c)
		}
	}
	send := calls[0]
	if !send.returnImmediately {
		t.Fatal("1.0 委派应带 returnImmediately（先拿任务 id，弃单才取消得了）")
	}
	if send.role != "ROLE_USER" || send.kind != "" || send.partKind != "" || send.messageID == "" || send.tenant != "acme" || send.text != "审查" {
		t.Fatalf("1.0 消息形态不符: %+v", send)
	}
	if sums := auditSummaries(evts, "a2a_history"); len(sums) != 1 || sums[0] != "[agent] 一零对端产出" {
		t.Fatalf("任务历史应转译为过程事件: %v", sums)
	}
}

// 弃单（超时）时按 1.0 的 CancelTask 取消远端任务——任务 id 在发送时应答里已拿到。
func TestA2AMemberV10CancelOnAbandon(t *testing.T) {
	p := newV10Peer(t, true)
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	deps := a2aMemberDeps{Name: "慢成员", Endpoint: p.srv.URL, Version: a2a.Version10, PollSec: 0.002}
	if _, err := a2aDelegateRun(ctx, deps, "任务", nil); err == nil {
		t.Fatal("超时应回错误")
	}
	// defer 的取消异步发出——轮询断言
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		for _, c := range p.recorded() {
			if c.method == "CancelTask" && c.version == "1.0" {
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("超时弃单后未对远端发出 CancelTask")
}

// 流式委派：1.0 的流只回帧不带 history——另取一次任务快照补齐过程转译源。
func TestA2AMemberV10StreamHistoryRefresh(t *testing.T) {
	p := newV10Peer(t, false)
	ctx, evts := withSink(context.Background())
	bt, err := newA2AMemberTool(a2aMemberDeps{Name: "流式一零成员", Endpoint: p.srv.URL, Version: a2a.Version10, Streaming: true})
	if err != nil {
		t.Fatal(err)
	}
	out, err := bt.(einotool.InvokableTool).InvokableRun(ctx, `{"request":"流式审查"}`)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out) != "一零对端产出" {
		t.Fatalf("流式合并结果应为对端产物: %s", out)
	}
	var methods []string
	for _, c := range p.recorded() {
		methods = append(methods, c.method)
	}
	if fmt.Sprint(methods) != "[SendStreamingMessage GetTask]" {
		t.Fatalf("流式后应另取一次任务快照: %v", methods)
	}
	if sums := auditSummaries(evts, "a2a_history"); len(sums) != 1 || sums[0] != "[agent] 一零对端产出" {
		t.Fatalf("流式后的任务历史应补齐并转译: %v", sums)
	}
}

// 装配期协商：1.0 卡片用卡片端点与版本；不支持的绑定、指向别处的接口、旧卡片各按口径回落并如实告警。
func TestAssembleA2AMembersNegotiateVersion(t *testing.T) {
	asm, st := newCLIFixture(t)
	mk := func(name, url, card string) string {
		t.Helper()
		c, err := st.CreateConnector(&store.Connector{
			Kind: store.ConnectorKindA2A, Name: name, Config: map[string]any{"url": url}, CardJSON: card,
		})
		if err != nil {
			t.Fatal(err)
		}
		return c.ID
	}
	base := "https://peer.example"
	idV10 := mk("一零", base+"/registered", `{"name":"p","supportedInterfaces":[{"url":"`+base+`/a2a","protocolBinding":"JSONRPC","protocolVersion":"1.0","tenant":"acme"},{"url":"`+base+`/a2a","protocolBinding":"JSONRPC","protocolVersion":"0.3"}]}`)
	idGRPC := mk("只有GRPC", base+"/g", `{"name":"p","supportedInterfaces":[{"url":"`+base+`/grpc","protocolBinding":"GRPC","protocolVersion":"1.0"}]}`)
	idForeign := mk("指向别处", base+"/cfg", `{"name":"p","supportedInterfaces":[{"url":"https://evil.example/a2a","protocolBinding":"JSONRPC","protocolVersion":"1.0"}]}`)
	idLegacy := mk("旧卡片", base+"/old", `{"name":"p","url":"https://a/legacy","protocolVersion":"1.0"}`)
	idNone := mk("没有卡片", base+"/none", "")

	coord := &store.Agent{Name: "协调者", Connectors: []string{idV10, idGRPC, idForeign, idLegacy, idNone}}
	specs, warns := asm.assembleA2AMemberSpecs(context.Background(), coord, map[string]string{}, assembleScope{})
	if len(specs) != 5 {
		t.Fatalf("五个连接器都应装配: %d（%v）", len(specs), warns)
	}
	byName := map[string]a2aMemberDeps{}
	for _, sp := range specs {
		byName[sp.Deps.Name] = sp.Deps
	}
	if d := byName["一零"]; d.Endpoint != base+"/a2a" || d.Version != a2a.Version10 || d.Tenant != "acme" {
		t.Fatalf("1.0 卡片应协商出卡片端点、1.0 与 tenant: %+v", d)
	}
	if d := byName["只有GRPC"]; d.Endpoint != base+"/g" || d.Version != a2a.Version03 {
		t.Fatalf("没有受支持的接口应回落配置端点＋0.3: %+v", d)
	}
	if d := byName["指向别处"]; d.Endpoint != base+"/cfg" || d.Version != a2a.Version10 {
		t.Fatalf("接口指向别处应沿用配置端点、版本照卡片: %+v", d)
	}
	for name, endpoint := range map[string]string{"旧卡片": base + "/old", "没有卡片": base + "/none"} {
		if d := byName[name]; d.Endpoint != endpoint || d.Version != a2a.Version03 {
			t.Fatalf("%s 应按 0.3＋配置端点: %+v", name, d)
		}
	}
	joined := strings.Join(warns, "\n")
	for _, want := range []string{"本平台都不支持", "指向别处"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("应告警「%s」: %v", want, warns)
		}
	}
	if len(warns) != 2 {
		t.Fatalf("只有不支持与指向别处两种情况告警: %v", warns)
	}

	// 成员画像：1.0 卡片的版本标签取 supportedInterfaces
	p := ExternalMemberProfile(&store.Connector{Kind: store.ConnectorKindA2A, CardJSON: `{"name":"p","supportedInterfaces":[{"protocolBinding":"JSONRPC","protocolVersion":"1.0"},{"protocolBinding":"JSONRPC","protocolVersion":"0.3"}]}`}, nil)
	if p["protocol"] != "1.0/0.3" || p["transport"] != "JSONRPC" {
		t.Fatalf("1.0 画像的版本与传输形态不符: %v", p)
	}
}
