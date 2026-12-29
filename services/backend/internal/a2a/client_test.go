package a2a

// REQ-416/M212 单测：A2A 委派客户端四行为——卡片真握手（成功/不可达/非卡片结构）、
// message/send+tasks/get 轮询至终态（artifacts 拼接）、JSON-RPC 错误转译、失败终态报错。
// 桩服务器与 server 端 wire 形态同构（a2a.go taskJSON）。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// stubA2A 端到端桩：卡片 + message/send（立即 working）+ tasks/get（第 N 次转 completed）。
type stubA2A struct {
	srv        *httptest.Server
	polls      atomic.Int32 // tasks/get 次数
	completeAt int32        // 第几次轮询回终态
	failMode   string       // "" | "rpc-error" | "failed-state" | "http500"
	sendErr    string
}

func newStubA2A(t *testing.T, failMode string) *stubA2A {
	s := &stubA2A{completeAt: 2, failMode: failMode}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/agent-card.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"name": "外部翻译官", "description": "中英互译", "url": "TBD",
			"preferredTransport": "JSONRPC",
			"skills":             []map[string]any{{"id": "s1", "name": "翻译", "description": "中英互译"}},
		})
	})
	mux.HandleFunc("POST /", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     any             `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		if s.failMode == "http500" {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("boom"))
			return
		}
		if s.failMode == "rpc-error" {
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID,
				"error": map[string]any{"code": -32001, "message": "task 不存在"}})
			return
		}
		switch req.Method {
		case "message/send":
			if s.sendErr != "" {
				_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID,
					"error": map[string]any{"code": -32602, "message": s.sendErr}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{
				"id": "task-1", "contextId": "conv-9", "kind": "task",
				"status": map[string]any{"state": "working", "timestamp": "now"},
			}})
		case "tasks/get":
			n := s.polls.Add(1)
			state := "working"
			artifact := map[string]any{}
			if n >= s.completeAt || s.failMode == "failed-state" {
				state = "completed"
				if s.failMode == "failed-state" {
					state = "failed"
				} else {
					artifact = map[string]any{"taskId": "task-1", "parts": []map[string]any{{"kind": "text", "text": "外部成员产出 A"}}}
				}
			}
			result := map[string]any{
				"id": "task-1", "contextId": "conv-9", "kind": "task",
				"status": map[string]any{"state": state, "timestamp": "now"},
			}
			if len(artifact) > 0 {
				result["artifacts"] = []map[string]any{artifact}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID,
				"error": map[string]any{"code": -32601, "message": "方法未支持"}})
		}
	})
	s.srv = httptest.NewServer(mux)
	t.Cleanup(s.srv.Close)
	return s
}

func TestFetchAgentCardHandshake(t *testing.T) {
	s := newStubA2A(t, "")
	card, raw, err := FetchAgentCard(context.Background(), s.srv.URL, nil, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if card.Name != "外部翻译官" || len(card.Skills) != 1 || card.Skills[0].Name != "翻译" {
		t.Fatalf("卡片解析不符: %+v", card)
	}
	if len(raw) == 0 || !strings.Contains(string(raw), "preferredTransport") {
		t.Fatal("卡片原文应保留")
	}
	// 不可达 → 报错
	if _, _, err := FetchAgentCard(context.Background(), "http://127.0.0.1:1", nil, time.Second); err == nil {
		t.Fatal("不可达应报错")
	}
	// 非卡片结构（缺 name）→ 报错
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"foo":"bar"}`))
	}))
	defer bad.Close()
	if _, _, err := FetchAgentCard(context.Background(), bad.URL, nil, time.Second); err == nil {
		t.Fatal("缺 name 应判非卡片")
	}
}

// REQ-675-b1a2/M485：卡地址多形态——显式直用、well-known 惯例优先、变体回退（404 与
// 200-非卡片推进下一候选；其余状态不回退）。
func TestFetchAgentCardMultiFormCardPath(t *testing.T) {
	writeCard := func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"name": "A2A", "url": "TBD", "preferredTransport": "JSONRPC", "skills": []map[string]any{},
		})
	}
	// ① 显式卡地址（无 well-known 前缀的变体路径）原样直用，不叠加推导
	mux := http.NewServeMux()
	mux.HandleFunc("GET /a2a/inst/agent-card.json", func(w http.ResponseWriter, _ *http.Request) { writeCard(w) })
	s1 := httptest.NewServer(mux)
	defer s1.Close()
	if _, _, err := FetchAgentCard(context.Background(), s1.URL+"/a2a/inst/agent-card.json", nil, 5*time.Second); err != nil {
		t.Fatalf("显式卡地址应直用: %v", err)
	}
	// ② 基址：well-known 404 → 回退变体命中
	s2 := httptest.NewServer(mux2For(writeCard, http.StatusNotFound))
	defer s2.Close()
	c, _, err := FetchAgentCard(context.Background(), s2.URL+"/a2a/inst", nil, 5*time.Second)
	if err != nil {
		t.Fatalf("404 应回退变体: %v", err)
	}
	if c.Name != "A2A" {
		t.Fatalf("回退卡片解析不符: %+v", c)
	}
	// ③ well-known 惯例存在即用（不再试变体）
	s3 := httptest.NewServer(mux3For(t, writeCard))
	defer s3.Close()
	if _, _, err := FetchAgentCard(context.Background(), s3.URL+"/a2a/inst", nil, 5*time.Second); err != nil {
		t.Fatalf("well-known 优先应命中: %v", err)
	}
	// ④ 200 但非卡片结构（如代理错误页）→ 同样推进下一候选
	mux4 := http.NewServeMux()
	mux4.HandleFunc("GET /a2a/inst/.well-known/agent-card.json", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>proxy</html>")) })
	mux4.HandleFunc("GET /a2a/inst/agent-card.json", func(w http.ResponseWriter, _ *http.Request) { writeCard(w) })
	s4 := httptest.NewServer(mux4)
	defer s4.Close()
	if _, _, err := FetchAgentCard(context.Background(), s4.URL+"/a2a/inst", nil, 5*time.Second); err != nil {
		t.Fatalf("200 非卡片应回退: %v", err)
	}
	// ⑤ 双候选均 404 → 聚合错误诚实列出两候选
	s5 := httptest.NewServer(http.NewServeMux())
	defer s5.Close()
	_, _, err = FetchAgentCard(context.Background(), s5.URL+"/a2a/inst", nil, 5*time.Second)
	if err == nil || !strings.Contains(err.Error(), "均未命中") || !strings.Contains(err.Error(), "well-known") {
		t.Fatalf("聚合错误不符: %v", err)
	}
	// ⑥ 非 404 失败（401）不回退——路径已命中，如实报错
	mux6 := http.NewServeMux()
	mux6.HandleFunc("GET /a2a/inst/.well-known/agent-card.json", func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "denied", http.StatusUnauthorized) })
	s6 := httptest.NewServer(mux6)
	defer s6.Close()
	_, _, err = FetchAgentCard(context.Background(), s6.URL+"/a2a/inst", nil, 5*time.Second)
	if err == nil || !strings.Contains(err.Error(), "HTTP 401") {
		t.Fatalf("401 应不回退如实报错: %v", err)
	}
}

// mux2For well-known 恒 404、变体命中（回退场景）。
func mux2For(writeCard func(http.ResponseWriter), wellKnownStatus int) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /a2a/inst/.well-known/agent-card.json", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "Not Found", wellKnownStatus)
	})
	mux.HandleFunc("GET /a2a/inst/agent-card.json", func(w http.ResponseWriter, _ *http.Request) { writeCard(w) })
	return mux
}

// mux3For well-known 命中、变体被触碰即失败（惯例优先场景）。
func mux3For(t *testing.T, writeCard func(http.ResponseWriter)) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /a2a/inst/.well-known/agent-card.json", func(w http.ResponseWriter, _ *http.Request) { writeCard(w) })
	mux.HandleFunc("GET /a2a/inst/agent-card.json", func(w http.ResponseWriter, _ *http.Request) {
		t.Error("well-known 已命中不应再试变体")
		writeCard(w)
	})
	return mux
}

func TestSendAndAwaitTerminal(t *testing.T) {
	s := newStubA2A(t, "")
	ctx := context.Background()
	rt, err := Send(ctx, s.srv.URL, nil, "翻译：hello")
	if err != nil {
		t.Fatal(err)
	}
	if rt.ID != "task-1" || rt.State != "working" {
		t.Fatalf("send 应回 working 任务: %+v", rt)
	}
	final, err := AwaitTerminal(ctx, s.srv.URL, nil, rt.ID, 10*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if final.State != "completed" || !strings.Contains(final.ArtifactText, "外部成员产出 A") {
		t.Fatalf("终态/artifacts 不符: %+v", final)
	}
	if s.polls.Load() < 2 {
		t.Fatal("应至少轮询两次至终态")
	}
}

func TestSendRPCErrorAndFailedState(t *testing.T) {
	// JSON-RPC 错误转译
	s := newStubA2A(t, "rpc-error")
	if _, err := Send(context.Background(), s.srv.URL, nil, "x"); err == nil || !strings.Contains(err.Error(), "-32001") {
		t.Fatalf("rpc 错误应转译: %v", err)
	}
	// 终态 failed → error 带 errorText
	s2 := newStubA2A(t, "failed-state")
	rt, err := Send(context.Background(), s2.srv.URL, nil, "x")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := AwaitTerminal(context.Background(), s2.srv.URL, nil, rt.ID, 10*time.Millisecond); err == nil || !strings.Contains(err.Error(), "failed") {
		t.Fatalf("failed 终态应报错: %v", err)
	}
}

// 协议回环：真 a2a.Service（stub RunFunc）×真 client——双实例狗粮的协议级验证
//（wire 形态双方零假设；message/send 异步任务化 + tasks/get 轮询 + artifacts 回传全链）。
func TestClientAgainstRealService(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ag, err := st.CreateAgent(&store.Agent{Name: "远端智能体", Description: "协议回环桩", MaxIteration: 3})
	if err != nil {
		t.Fatal(err)
	}
	svc := New(st)
	svc.BaseURL = "http://stub-base"
	svc.RunFunc = func(_ context.Context, _ *store.Conversation, _ *store.Agent, _ string, input string) (string, error) {
		return "回环结果：" + input, nil
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/a2a/agents/{id}/.well-known/agent-card.json", func(w http.ResponseWriter, r *http.Request) {
		svc.HandleCard(w, r, r.PathValue("id"))
	})
	mux.HandleFunc("POST /api/a2a/agents/{id}", func(w http.ResponseWriter, r *http.Request) {
		svc.HandleRPC(w, r, r.PathValue("id"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	endpoint := srv.URL + "/api/a2a/agents/" + ag.ID
	ctx := context.Background()
	card, _, err := FetchAgentCard(ctx, endpoint, nil, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if card.Name != "远端智能体" {
		t.Fatalf("卡片名不符: %+v", card)
	}
	rt, err := Send(ctx, endpoint, nil, "你好")
	if err != nil {
		t.Fatal(err)
	}
	if rt.State == "completed" {
		if !strings.Contains(rt.ArtifactText, "回环结果") {
			t.Fatalf("同步终态应带 artifacts: %+v", rt)
		}
		return
	}
	final, err := AwaitTerminal(ctx, endpoint, nil, rt.ID, 10*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if final.State != "completed" || !strings.Contains(final.ArtifactText, "回环结果：你好") {
		t.Fatalf("回环终态不符: %+v err=%v", final, err)
	}
}
