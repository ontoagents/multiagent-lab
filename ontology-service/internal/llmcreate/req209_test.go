package llmcreate

// REQ-209 卫星出站凭证透传单测：①PLATFORM_TOKEN 设置时代理调用附加 X-Platform-Token，
// 未设置不附加（本机回环豁免口径零变化）；②非 2xx 按状态归一透出（REQ-209 顺修——
// 原实现只认响应体 error 字段，401 准入 JSON 凑巧带 error 才可见，非 JSON 体误报解析失败）。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestProxyTokenHeader_Req209(t *testing.T) {
	var mu sync.Mutex
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = r.Header.Get("X-Platform-Token")
		mu.Unlock()
		_, _ = w.Write([]byte(`{"draft_json":"{\"reply\":\"好\"}","usage":null}`))
	}))
	defer srv.Close()
	c := New(srv.URL)

	t.Setenv("PLATFORM_TOKEN", "tok-abc")
	if _, _, err := c.RawChat(context.Background(), "归纳"); err != nil {
		t.Fatalf("RawChat: %v", err)
	}
	mu.Lock()
	h := got
	mu.Unlock()
	if h != "tok-abc" {
		t.Fatalf("设置 PLATFORM_TOKEN 后应附加 X-Platform-Token，得到 %q", h)
	}

	t.Setenv("PLATFORM_TOKEN", "")
	if _, _, err := c.RawChat(context.Background(), "归纳"); err != nil {
		t.Fatalf("RawChat: %v", err)
	}
	mu.Lock()
	h = got
	mu.Unlock()
	if h != "" {
		t.Fatalf("未启用（空串）不应附加凭证头，得到 %q", h)
	}
}

func TestProxyStatusNormalization_Req209(t *testing.T) {
	// 401+JSON error 体：状态码与原文都透出（部署面凭证缺失可诊断）
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"需要访问凭证：本平台已启用 PLATFORM_TOKEN"}`))
	}))
	defer srv.Close()
	_, _, err := New(srv.URL).RawChat(context.Background(), "归纳")
	if err == nil {
		t.Fatal("401 应带错误返回")
	}
	if !strings.Contains(err.Error(), "HTTP 401") || !strings.Contains(err.Error(), "需要访问凭证") {
		t.Fatalf("401 应归一透出状态码与原文，得到 %q", err.Error())
	}

	// 502+非 JSON 体：状态码兜底，不再误报「响应解析失败」
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`<html>Bad Gateway</html>`))
	}))
	defer srv2.Close()
	_, _, err = New(srv2.URL).RawChat(context.Background(), "归纳")
	if err == nil {
		t.Fatal("502 应带错误返回")
	}
	if !strings.Contains(err.Error(), "HTTP 502") || strings.Contains(err.Error(), "解析失败") {
		t.Fatalf("非 JSON 错误体应按状态码兜底，得到 %q", err.Error())
	}
}
