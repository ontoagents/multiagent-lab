package api

// REQ-659/M467：a2a 连接器握手回执显示卡片声明的协议版本——1.0 形态的卡片（supportedInterfaces）
// 报「A2A 1.0/0.3」；拉卡片时带 A2A-Version 头（本平台两个版本都支持，声明最新的）。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestConnectorA2AHandshakeShowsVersions(t *testing.T) {
	var cardVersion atomic.Value // 卡片请求带的 A2A-Version 头
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "agent-card.json") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		cardVersion.Store(r.Header.Get("A2A-Version"))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"name": "一零对端", "description": "d",
			"supportedInterfaces": []map[string]any{
				{"url": srv.URL, "protocolBinding": "JSONRPC", "protocolVersion": "1.0"},
				{"url": srv.URL, "protocolBinding": "JSONRPC", "protocolVersion": "0.3"},
			},
			"skills": []map[string]any{{"id": "s1", "name": "编码"}},
		})
	}))
	defer srv.Close()

	s := newConnectorAPIFixture(t)
	w := doConnectorReq(s, "POST", "/api/connectors", map[string]any{
		"kind": "a2a", "name": "一零成员", "config": map[string]any{"url": srv.URL},
	})
	if w.Code != http.StatusCreated {
		t.Fatalf("a2a 注册应成功: %d %s", w.Code, w.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &created)

	w = doConnectorReq(s, "POST", "/api/connectors/"+created.ID+"/test", nil)
	var tr struct {
		OK     bool   `json:"ok"`
		Detail string `json:"detail"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &tr)
	if !tr.OK || !strings.HasSuffix(tr.Detail, "），A2A 1.0/0.3") {
		t.Fatalf("握手回执应显示卡片声明的协议版本: %s", w.Body.String())
	}
	if got, _ := cardVersion.Load().(string); got != "1.0" {
		t.Fatalf("拉卡片应声明本平台支持的最新版本，得 %q", got)
	}
}
