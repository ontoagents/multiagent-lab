package platformtoken

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestAttach 附凭证语义三象限：设置=附加 X-Platform-Token；空串/纯空白=不附加
// （本机回环豁免口径零变化）；同请求对象可复用（Header 覆盖语义）。
func TestAttach(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("X-Platform-Token")
	}))
	defer srv.Close()

	do := func() {
		req, err := http.NewRequest(http.MethodPost, srv.URL, nil)
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		resp, err := http.DefaultClient.Do(Attach(req))
		if err != nil {
			t.Fatalf("do: %v", err)
		}
		resp.Body.Close()
	}

	t.Setenv("PLATFORM_TOKEN", "tok-123")
	do()
	if got != "tok-123" {
		t.Fatalf("设置 PLATFORM_TOKEN 后应携带 X-Platform-Token，得到 %q", got)
	}

	t.Setenv("PLATFORM_TOKEN", "")
	got = ""
	do()
	if got != "" {
		t.Fatalf("未启用（空串）不应附加凭证头，得到 %q", got)
	}

	t.Setenv("PLATFORM_TOKEN", "   ")
	got = ""
	do()
	if got != "" {
		t.Fatalf("纯空白等同未启用，不应附加凭证头，得到 %q", got)
	}
}

// TestTokenTrim 取值修剪口径与 backend accessToken 一致（TrimSpace）。
func TestTokenTrim(t *testing.T) {
	t.Setenv("PLATFORM_TOKEN", "  abc  ")
	if got := Token(); got != "abc" {
		t.Fatalf("Token 应 TrimSpace，得到 %q", got)
	}
}
