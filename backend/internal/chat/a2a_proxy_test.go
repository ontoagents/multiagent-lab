package chat

// REQ-625/M471（专题档 §8.4）：代理 agent（A2A 执行后端）——runtime_backend=a2a 时整次运行
// 转发外部 Agent（复用 a2a 成员委派链，本地零 LLM 调用）；连接器解析人话错误与自环拒绝（REQ-624 对称）。

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// 一零对端桩：SendImmediate 阻塞至终态（答案文本随产物回传）；卡片 1.0 形态。
func newProxyPeer(t *testing.T, answer string) *httptest.Server {
	t.Helper()
	var req struct {
		ID    any             `json:"id"`
		Method string         `json:"method"`
		Params struct {
			Configuration struct {
				ReturnImmediately bool `json:"returnImmediately"`
			} `json:"configuration"`
		} `json:"params"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "agent-card.json") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name": "外部专家",
				"supportedInterfaces": []map[string]any{
					{"url": "http://placeholder/registered", "protocolBinding": "JSONRPC", "protocolVersion": "1.0"},
				},
				"capabilities": map[string]any{"streaming": false},
			})
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		state := "TASK_STATE_WORKING"
		if req.Params.Configuration.ReturnImmediately {
			state = "TASK_STATE_COMPLETED" // 立即返回+轮询路径：直接回终态任务
		}
		task := map[string]any{
			"id": "t-1", "contextId": "c-1",
			"status": map[string]any{"state": state},
			"artifacts": []map[string]any{{"artifactId": "a-1", "parts": []map[string]any{{"text": answer}}}},
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"task": task}})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func proxyFixture(t *testing.T, peerURL, cardJSON string, connectors []string) (*Service, *store.Conversation, *store.Agent) {
	t.Helper()
	asm, st := newCLIFixture(t)
	svc := &Service{Store: st, Assembler: asm}
	if _, err := st.CreateConnector(&store.Connector{
		Kind: store.ConnectorKindA2A, Name: "外部专家",
		Config: map[string]any{"url": peerURL}, CardJSON: cardJSON,
	}); err != nil {
		t.Fatal(err)
	}
	ag, err := st.CreateAgent(&store.Agent{Name: "代理", RuntimeBackend: "a2a", Connectors: connectors})
	if err != nil {
		t.Fatal(err)
	}
	conv, err := st.CreateConversation(&store.Conversation{ID: store.NewID(), Scope: "agent", AgentID: &ag.ID})
	if err != nil {
		t.Fatal(err)
	}
	return svc, conv, ag
}

func proxyConnectorID(t *testing.T, svc *Service) string {
	t.Helper()
	all, err := svc.Store.ListConnectors()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 {
		t.Fatalf("应恰一个连接器: %d", len(all))
	}
	return all[0].ID
}

// 直聊转发：输入转发外部 Agent、全文回传为助手消息（本地零 LLM 调用）。
func TestA2AProxyRun(t *testing.T) {
	peer := newProxyPeer(t, "外部专家结论")
	card := fmt.Sprintf(`{"name":"外部专家","supportedInterfaces":[{"url":"%s/registered","protocolBinding":"JSONRPC","protocolVersion":"1.0"}]}`, peer.URL)
	svc, conv, ag := proxyFixture(t, peer.URL, card, nil)
	ag.Connectors = []string{proxyConnectorID(t, svc)}
	res, err := svc.runA2AProxy(context.Background(), conv, ag, "run-1", "帮我看看这个设计", func(*Event) {})
	if err != nil {
		t.Fatal(err)
	}
	if res.Error != "" {
		t.Fatalf("应成功: %s", res.Error)
	}
	msgs, err := svc.Store.ListMessages(conv.ID)
	if err != nil {
		t.Fatal(err)
	}
	last := ""
	for _, m := range msgs {
		if m.Role == "assistant" {
			last = m.Content
		}
	}
	if !strings.Contains(last, "外部专家结论") {
		t.Fatalf("外部全文应回传为助手消息: %q", last)
	}
	if res.AssistantMessageID == "" {
		t.Fatal("应回填助手消息 id")
	}
}

// 连接器解析人话错误：零授权＝run.error（不 panic 不静默）。
func TestA2AProxyNoConnector(t *testing.T) {
	peer := newProxyPeer(t, "x")
	svc, conv, ag := proxyFixture(t, peer.URL, `{"name":"x"}`, nil)
	res, err := svc.runA2AProxy(context.Background(), conv, ag, "run-1", "输入", func(*Event) {})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Error, "a2a 连接器") {
		t.Fatalf("应人话报连接器解析失败: %q", res.Error)
	}
}

// 自环拒绝（REQ-624 对称）：指向本平台 A2A 面＝run.error。
func TestA2AProxySelfLoop(t *testing.T) {
	t.Setenv("ADDR", "127.0.0.1:8099")
	svc, conv, ag := proxyFixture(t, "http://127.0.0.1:8099/api/a2a/agents/x", `{"name":"x"}`, nil)
	ag.Connectors = []string{proxyConnectorID(t, svc)}
	res, err := svc.runA2AProxy(context.Background(), conv, ag, "run-1", "输入", func(*Event) {})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Error, "自引用") {
		t.Fatalf("自引用应拒绝: %q", res.Error)
	}
}
