package chat

// REQ-624/M470：装配侧自环拦截——指向本平台 A2A 面（环回主机+本平台端口+/api/a2a/ 前缀）的
// a2a 连接器跳过装配并人话告警（对称 fetchMCPEndpoint 的 MCP 自引用拒绝）。

import (
	"context"
	"strings"
	"testing"

	"github.com/ontoagents/ontoagents/backend/internal/store"
)

func TestAssembleA2ASelfLoopSkipped_Req624(t *testing.T) {
	t.Setenv("ADDR", "127.0.0.1:8099")
	asm, st := newCLIFixture(t)
	mk := func(name, url string) string {
		t.Helper()
		c, err := st.CreateConnector(&store.Connector{
			Kind: store.ConnectorKindA2A, Name: name, Config: map[string]any{"url": url},
		})
		if err != nil {
			t.Fatal(err)
		}
		return c.ID
	}
	idSelf := mk("自环成员", "http://127.0.0.1:8099/api/a2a/agents/x")
	idPeer := mk("真对端", "https://peer.example/registered")
	coord := &store.Agent{Name: "协调者", Connectors: []string{idSelf, idPeer}}
	specs, warns := asm.assembleA2AMemberSpecs(context.Background(), coord, map[string]string{}, assembleScope{})
	if len(specs) != 1 || specs[0].Deps.Name != "真对端" {
		t.Fatalf("自环连接器应跳过、真对端应装配: %+v（%v）", specs, warns)
	}
	joined := strings.Join(warns, "\n")
	if !strings.Contains(joined, "自引用") || !strings.Contains(joined, "自环成员") {
		t.Fatalf("应人话告警自引用: %v", warns)
	}
}
