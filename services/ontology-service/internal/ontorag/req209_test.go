package ontorag

// REQ-209 卫星出站凭证透传单测：embedding 代理调用附加 X-Platform-Token（设置=附加/
// 未设置=不附加），401 按状态归一透出（与 llmcreate.callProxy 同口径）。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestEmbedTokenHeader_Req209(t *testing.T) {
	var mu sync.Mutex
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = r.Header.Get("X-Platform-Token")
		mu.Unlock()
		_, _ = w.Write([]byte(`{"vectors":[[0.1,0.2]]}`))
	}))
	defer srv.Close()
	c := NewClient(srv.URL)

	t.Setenv("PLATFORM_TOKEN", "tok-abc")
	if _, err := c.Embed(context.Background(), []string{"概念A"}); err != nil {
		t.Fatalf("Embed: %v", err)
	}
	mu.Lock()
	h := got
	mu.Unlock()
	if h != "tok-abc" {
		t.Fatalf("设置 PLATFORM_TOKEN 后应附加 X-Platform-Token，得到 %q", h)
	}

	t.Setenv("PLATFORM_TOKEN", "")
	if _, err := c.Embed(context.Background(), []string{"概念A"}); err != nil {
		t.Fatalf("Embed: %v", err)
	}
	mu.Lock()
	h = got
	mu.Unlock()
	if h != "" {
		t.Fatalf("未启用（空串）不应附加凭证头，得到 %q", h)
	}
}

func TestEmbedStatusNormalization_Req209(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"需要访问凭证：本平台已启用 PLATFORM_TOKEN"}`))
	}))
	defer srv.Close()
	_, err := NewClient(srv.URL).Embed(context.Background(), []string{"概念A"})
	if err == nil {
		t.Fatal("401 应带错误返回")
	}
	if !strings.Contains(err.Error(), "HTTP 401") || !strings.Contains(err.Error(), "需要访问凭证") {
		t.Fatalf("401 应归一透出状态码与原文，得到 %q", err.Error())
	}
}
