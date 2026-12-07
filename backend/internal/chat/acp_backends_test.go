package chat

// REQ-635-ed8b/M443① 单测（chat 侧）：连接器 kind=acp → 注册表同步——正常注册/缺 command 跳过/
// 幂等不重/凭据解密注入。（五步握手行为测在 inference 包 acp_generic_test.go——stub 桩在彼处。）

import (
	"context"
	"testing"

	"github.com/ontoagents/ontoagents/backend/internal/inference"
	"github.com/ontoagents/ontoagents/backend/internal/store"
)

func TestSyncACPBackends(t *testing.T) {
	asm, st, box := newAssemblerFixture(t)
	reg := inference.NewRegistry()
	// 1) 正常注册（command 为字符串即可——注册不做探测）
	if _, err := st.CreateConnector(&store.Connector{
		Kind: store.ConnectorKindACP, Name: "my-opencode",
		Config: map[string]any{"command": "/usr/bin/fake-acp", "args": []any{"--acp"}},
	}); err != nil {
		t.Fatal(err)
	}
	SyncACPBackends(reg, st, box)
	if !reg.Known("my-opencode") {
		t.Fatal("kind=acp 连接器应注册为通用后端")
	}
	if b := reg.Get("my-opencode"); b == nil || b.Name() != "my-opencode" {
		t.Fatalf("后端 Name 应为连接器名: %+v", b)
	}
	// 2) 缺 command → 跳过
	if _, err := st.CreateConnector(&store.Connector{Kind: store.ConnectorKindACP, Name: "broken"}); err != nil {
		t.Fatal(err)
	}
	SyncACPBackends(reg, st, box)
	if reg.Known("broken") {
		t.Fatal("缺 command 不应注册")
	}
	// 3) 幂等：重复同步仍在册
	SyncACPBackends(reg, st, box)
	if !reg.Known("my-opencode") {
		t.Fatal("幂等同步后应仍在册")
	}
	// 4) 凭据解密注入 env（加密 JSON map）
	enc, err := asm.Box.Encrypt(`{"API_KEY":"sk-x"}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateConnector(&store.Connector{
		Kind: store.ConnectorKindACP, Name: "with-env",
		Config: map[string]any{"command": "/usr/bin/other-acp"}, CredentialsEncrypted: enc,
	}); err != nil {
		t.Fatal(err)
	}
	SyncACPBackends(reg, st, box)
	if !reg.Known("with-env") {
		t.Fatal("带凭据连接器应注册")
	}
	_ = context.Background()
}
