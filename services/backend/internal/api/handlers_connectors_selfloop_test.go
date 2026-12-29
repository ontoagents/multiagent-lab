package api

// REQ-624/M470：A2A 自环防护——指向本平台 A2A 面（环回主机+本平台端口+/api/a2a/ 前缀）的
// 连接器注册 400 拒绝；非本平台端口/真机形态不误杀（走既有握手闸门语义）。判定函数与
// 装配侧跳过告警在 chat 包（IsSelfA2AEndpoint / assembleA2AMemberSpecs）。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/ontoagents/ontoagents/backend/internal/chat"
)

func TestIsSelfA2AEndpoint_Req624(t *testing.T) {
	t.Setenv("ADDR", "127.0.0.1:8099")
	cases := []struct {
		url  string
		want bool
		note string
	}{
		{"http://127.0.0.1:8099/api/a2a/agents/x", true, "环回+本平台端口+/api/a2a/ 前缀=自引用"},
		{"http://localhost:8099/api/a2a/agents/x/", true, "localhost 同判（尾斜杠归一）"},
		{"http://127.0.0.1:8099/api/a2a/agents/x?x=1", true, "查询参数不干扰"},
		{"http://127.0.0.1:9000/api/a2a/agents/x", false, "非本平台端口不误杀"},
		{"https://fan-systems.org/api/a2a/agents/x", false, "非环回主机不误杀"},
		{"http://127.0.0.1:8099/api/tasks", false, "非 A2A 面路径不算"},
		{"", false, "空安全"},
	}
	for _, c := range cases {
		if got := chat.IsSelfA2AEndpoint(c.url); got != c.want {
			t.Fatalf("%s: got %v want %v (%s)", c.note, got, c.want, c.url)
		}
	}
}

func TestConnectorA2ASelfLoopRejected_Req624(t *testing.T) {
	t.Setenv("ADDR", "127.0.0.1:8099")
	s := newConnectorAPIFixture(t)
	w := doConnectorReq(s, "POST", "/api/connectors", map[string]any{
		"kind": "a2a", "name": "self-loop", "config": map[string]any{"url": "http://127.0.0.1:8099/api/a2a/agents/x"},
	})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("自引用注册应 400: %d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "自引用") {
		t.Fatalf("人话回执应说明自引用: %s", w.Body.String())
	}
	// 非本平台端口不按自引用拒绝（走既有握手闸门语义——不可达=握手失败 400）
	w2 := doConnectorReq(s, "POST", "/api/connectors", map[string]any{
		"kind": "a2a", "name": "peer-other-port", "config": map[string]any{"url": "http://127.0.0.1:9000/api/a2a/agents/x"},
	})
	if strings.Contains(w2.Body.String(), "自引用") {
		t.Fatalf("非本平台端口不应按自引用拒绝: %d %s", w2.Code, w2.Body.String())
	}
}
