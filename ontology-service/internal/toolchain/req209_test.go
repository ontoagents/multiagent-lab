package toolchain

// REQ-209 卫星出站凭证透传单测：生命周期经主平台反代的两个出站面（fetchProfiles GET /
// ApplyAction POST）附加 X-Platform-Token——设置=附加，未设置=不附加。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestLifecycleTokenHeader_Req209(t *testing.T) {
	var mu sync.Mutex
	var got string
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = r.Header.Get("X-Platform-Token")
		gotPath = r.URL.Path
		mu.Unlock()
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`[]`)) // fetchProfiles：空方案清单
			return
		}
		_, _ = w.Write([]byte(`{}`)) // ApplyAction：反代 200
	}))
	defer srv.Close()

	t.Setenv("PLATFORM_TOKEN", "tok-abc")
	if _, err := Plan(context.Background(), srv.URL, map[string]int{}, nil); err != nil {
		t.Fatalf("Plan: %v", err)
	}
	mu.Lock()
	h, p := got, gotPath
	mu.Unlock()
	if h != "tok-abc" || p != "/api/runtime-profiles" {
		t.Fatalf("Plan(GET /api/runtime-profiles) 应附加凭证（got=%q path=%q）", h, p)
	}

	if err := ApplyAction(context.Background(), srv.URL, LifecycleAction{ProfileID: "p1", Action: "start"}); err != nil {
		t.Fatalf("ApplyAction: %v", err)
	}
	mu.Lock()
	h, p = got, gotPath
	mu.Unlock()
	if h != "tok-abc" || p != "/api/runtime-profiles/p1/start" {
		t.Fatalf("ApplyAction(POST 反代) 应附加凭证（got=%q path=%q）", h, p)
	}

	t.Setenv("PLATFORM_TOKEN", "")
	if err := ApplyAction(context.Background(), srv.URL, LifecycleAction{ProfileID: "p1", Action: "reload"}); err != nil {
		t.Fatalf("ApplyAction: %v", err)
	}
	mu.Lock()
	h = got
	mu.Unlock()
	if h != "" {
		t.Fatalf("未启用（空串）不应附加凭证头，得到 %q", h)
	}
}
