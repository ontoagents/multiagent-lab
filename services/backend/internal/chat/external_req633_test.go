package chat

// REQ-633-3e1c/M441 单测：外部运行时文件系统访问（Cwd 直传）+平台 /mcp 受信注入+成员通道 channel=acp。

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/ontoagents/ontoagents/backend/internal/inference"
	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// TestExternalFSAcccessCwd 开关开→Cwd=绑定目录+非沙箱 warning；关→无 Cwd（存量）。
func TestExternalFSAcccessCwd(t *testing.T) {
	var mu sync.Mutex
	var capturedCwd string
	var warned bool
	s, st := extTestService(t, func(req *inference.RunRequest) {
		mu.Lock()
		capturedCwd = req.Cwd
		mu.Unlock()
	})
	wd := t.TempDir()
	// 开：开关+WorkDir → Cwd 直传+warning
	agOn, err := st.CreateAgent(&store.Agent{Name: "fs-on", InferenceBackend: "fake-acp", WorkDir: wd, ExternalFSAcccess: true})
	if err != nil {
		t.Fatal(err)
	}
	conv, _ := st.CreateConversation(&store.Conversation{Title: "fs", Scope: "agent", AgentID: &agOn.ID})
	if _, err := s.runExternal(context.Background(), conv, agOn, "r-fs", "输入", 0, func(e *Event) {
		mu.Lock()
		if e.Type == "run.warning" && strings.Contains(string(e.Data), "非沙箱") {
			warned = true
		}
		mu.Unlock()
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if capturedCwd != wd {
		t.Fatalf("开关开应直传 Cwd=绑定目录: %q", capturedCwd)
	}
	if !warned {
		t.Fatalf("应发非沙箱 run.warning")
	}
	mu.Unlock()
	// 关（存量缺省）→ 无 Cwd
	agOff, _ := st.CreateAgent(&store.Agent{Name: "fs-off", InferenceBackend: "fake-acp", WorkDir: wd})
	conv2, _ := st.CreateConversation(&store.Conversation{Title: "fs2", Scope: "agent", AgentID: &agOff.ID})
	mu.Lock()
	capturedCwd = ""
	mu.Unlock()
	if _, err := s.runExternal(context.Background(), conv2, agOff, "r-fs2", "输入", 0, func(*Event) {}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if capturedCwd != "" {
		t.Fatalf("开关关不应传 Cwd: %q", capturedCwd)
	}
	mu.Unlock()
}

// TestExternalMCPRefsSelfInject 平台自身 /mcp 受信注入（McpServe 开+Token→platform-self 引用；
// 关→不注入；连接器自环防线不受影响——防线只拦连接器配置，本引用为有意自引用直append）。
func TestExternalMCPRefsSelfInject(t *testing.T) {
	s, st := extTestService(t, nil)
	emit := func(ev *Event) {}
	// 开+Token → 注入 platform-self
	ag, _ := st.CreateAgent(&store.Agent{Name: "self-mcp", McpServe: store.McpServe{Enabled: true, Token: "tok-123"}})
	refs := s.externalMCPRefs(context.Background(), &store.Conversation{ID: "c1"}, ag, "r", emit)
	found := false
	for _, r := range refs {
		if r.Name == "platform-self" && strings.Contains(r.URL, "/mcp") && strings.Contains(r.Headers["Authorization"], "tok-123") {
			found = true
		}
	}
	if !found {
		t.Fatalf("应注入 platform-self 引用: %+v", refs)
	}
	// 关 → 不注入
	ag2, _ := st.CreateAgent(&store.Agent{Name: "no-self-mcp"})
	refs2 := s.externalMCPRefs(context.Background(), &store.Conversation{ID: "c2"}, ag2, "r", emit)
	for _, r := range refs2 {
		if r.Name == "platform-self" {
			t.Fatalf("开关关不应注入 platform-self: %+v", refs2)
		}
	}
	// 连接器自环防线仍在（防线只拦连接器配置——有意自引用直 append 不经防线）
	bad, _ := st.CreateConnector(&store.Connector{Kind: store.ConnectorKindMCP, Name: "self-loop", Config: map[string]any{"url": "http://127.0.0.1:8080/mcp"}})
	ag3, _ := st.CreateAgent(&store.Agent{Name: "guard", Connectors: []string{bad.ID}, McpServe: store.McpServe{Enabled: true, Token: "t"}})
	refs3 := s.externalMCPRefs(context.Background(), &store.Conversation{ID: "c3"}, ag3, "r", emit)
	for _, r := range refs3 {
		if r.Name == "self-loop" {
			t.Fatalf("连接器自环防线应拦截: %+v", refs3)
		}
	}
	if len(refs3) != 1 || refs3[0].Name != "platform-self" {
		t.Fatalf("防线拦截后应仅存 platform-self: %+v", refs3)
	}
}

// TestCLIChannelOf channel 标注：acp 后端→acp，其余→cli。
func TestCLIChannelOf(t *testing.T) {
	if cliChannelOf("deepseek-harness-acp") != "acp" {
		t.Fatal("acp 后端应标 acp")
	}
	if cliChannelOf("claude-code") != "cli" {
		t.Fatal("cli 后端应标 cli")
	}
}
