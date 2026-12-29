package inference

// REQ-635-ed8b/M443 单测（inference 侧）：通用 ACP 后端五步握手——沿 stubACP 桩
//（initialize/session/new/prompt/update 事件转译复用同一 acpSession 栈）。

import (
	"context"
	"strings"
	"testing"
)

// TestGenericACPBackendHandshake 通用后端完成一轮 prompt（事件转译同栈）。
func TestGenericACPBackendHandshake(t *testing.T) {
	bin := stubOnPath(t)
	b, err := NewGenericACPBackend(ACPBackendConfig{Name: "gen-acp", Command: bin})
	if err != nil {
		t.Fatal(err)
	}
	if b.Name() != "gen-acp" {
		t.Fatalf("Name 应为配置名: %q", b.Name())
	}
	if !b.Probe(context.Background()).Available {
		t.Fatal("stub 应可探测（PATH+--version 退出 0）")
	}
	var got strings.Builder
	req := &RunRequest{UserInput: "你好", SessionID: "conv-gen", Prompt: "你好"}
	if err := b.Run(context.Background(), req, func(ev Event) {
		if ev.Type == "message.delta" {
			if d, ok := ev.Data["delta"].(string); ok {
				got.WriteString(d)
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.String(), "mode=new") {
		t.Fatalf("通用后端应完成五步握手: %q", got.String())
	}
}
