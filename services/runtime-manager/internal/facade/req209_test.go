package facade

// REQ-209 卫星出站凭证透传单测：companion 归属解析（GET /api/companion/graph-owner）
// 附加 X-Platform-Token——设置=附加，未设置=不附加。

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestCompanionOwnerTokenHeader_Req209(t *testing.T) {
	var mu sync.Mutex
	var got string
	ownerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = r.Header.Get("X-Platform-Token")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"agent_id":"agt-owner","ontology_id":"onto1","graph":"http://eino-lab/graph/ont-onto1"}`))
	}))
	defer ownerSrv.Close()
	t.Setenv("PLATFORM_API_URL", ownerSrv.URL)

	t.Setenv("PLATFORM_TOKEN", "tok-abc")
	f := &Facade{}
	oid, err := f.companionOntologyOf("agt-owner", "")
	if err != nil {
		t.Fatalf("companionOntologyOf: %v", err)
	}
	if oid != "onto1" {
		t.Fatalf("归属解析结果不符: %q", oid)
	}
	mu.Lock()
	h := got
	mu.Unlock()
	if h != "tok-abc" {
		t.Fatalf("设置 PLATFORM_TOKEN 后 graph-owner 调用应附加 X-Platform-Token，得到 %q", h)
	}

	t.Setenv("PLATFORM_TOKEN", "")
	if _, err := f.companionOntologyOf("agt-owner", ""); err != nil {
		t.Fatalf("companionOntologyOf: %v", err)
	}
	mu.Lock()
	h = got
	mu.Unlock()
	if h != "" {
		t.Fatalf("未启用（空串）不应附加凭证头，得到 %q", h)
	}
}
