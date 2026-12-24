package api

// REQ-672/673 回归护栏（2026-12-24）：智能体工作目录校验端点与任务产物文件读取端点——
// 重点覆盖 getTaskFile 的安全根约束（越界/逃逸拒绝）与 validateAgentDir 分字段直连。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ontoagents/ontoagents/backend/internal/chat"
	"github.com/ontoagents/ontoagents/backend/internal/store"
)

func newTaskFileFixture(t *testing.T) (*Server, *http.ServeMux, string, *store.Task) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	workDir := t.TempDir() // 智能体工作目录（绝对路径、存在——resolveWorkRoot 直接采纳）
	s := &Server{
		Store: st,
		Chat:  chat.NewService(st, &chat.Assembler{Store: st}, nil),
		Mux:   http.NewServeMux(), // {id} 通配的 PathValue 只有经真实 mux 分发才填充
	}
	s.registerTaskRoutes()
	ag, err := st.CreateAgent(&store.Agent{Name: "tf", WorkDir: workDir})
	if err != nil {
		t.Fatal(err)
	}
	eng, err := st.CreateEngineering(&store.Engineering{Name: "eng-tf"})
	if err != nil {
		t.Fatal(err)
	}
	tk, err := st.CreateTask(&store.Task{EngineeringID: eng.ID, Title: "产物预览", AssigneeType: store.AssigneeAgent, AssigneeID: ag.ID})
	if err != nil {
		t.Fatal(err)
	}
	return s, s.Mux, workDir, tk
}

func TestGetTaskFileSafeRoot(t *testing.T) {
	_, mux, workDir, tk := newTaskFileFixture(t)
	if err := os.WriteFile(filepath.Join(workDir, "out.md"), []byte("# 产物"), 0o644); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir() // 工作根之外的目录
	if err := os.WriteFile(filepath.Join(other, "secret.txt"), []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	call := func(p string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/tasks/"+tk.ID+"/file?path="+p, nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	// 相对路径：200 + 正文
	if rec := call("out.md"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "# 产物") {
		t.Fatalf("相对路径应可读: %d %s", rec.Code, rec.Body.String())
	}
	// 目录内绝对路径（交付卡产物记录的形态）：200
	if rec := call(filepath.Join(workDir, "out.md")); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "# 产物") {
		t.Fatalf("目录内绝对路径应可读: %d %s", rec.Code, rec.Body.String())
	}
	// 根外绝对路径：400 拒绝
	if rec := call(filepath.Join(other, "secret.txt")); rec.Code != http.StatusBadRequest {
		t.Fatalf("根外绝对路径应 400: %d %s", rec.Code, rec.Body.String())
	}
	// .. 逃逸：400 拒绝（SafeJoin）
	if rec := call("..%2F..%2Fsecret.txt"); rec.Code != http.StatusBadRequest {
		t.Fatalf(".. 逃逸应 400: %d %s", rec.Code, rec.Body.String())
	}
	// 目录不存在/是目录：404/400 诚实反馈
	if rec := call("missing.txt"); rec.Code != http.StatusNotFound {
		t.Fatalf("不存在文件应 404: %d", rec.Code)
	}
}

func TestValidateAgentDirFields(t *testing.T) {
	s, _, _, _ := newTaskFileFixture(t)
	call := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/agents/validate-dir", strings.NewReader(body))
		rec := httptest.NewRecorder()
		s.validateAgentDir(rec, req)
		return rec
	}
	// 相对路径：format_ok=false（分字段直连，非硬失败）
	rec := call(`{"dir":"relative/dir"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"format_ok":false`) || !strings.Contains(rec.Body.String(), "绝对路径") {
		t.Fatalf("相对路径应 format_ok=false: %d %s", rec.Code, rec.Body.String())
	}
	// 存在的绝对目录：全绿
	rec = call(`{"dir":` + quoteJSON(t.TempDir()) + `}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"format_ok":true`) || !strings.Contains(rec.Body.String(), `"exists":true`) || !strings.Contains(rec.Body.String(), `"is_dir":true`) {
		t.Fatalf("存在的绝对目录应全绿: %d %s", rec.Code, rec.Body.String())
	}
	// 空目录：400
	if rec := call(`{"dir":""}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("空 dir 应 400: %d", rec.Code)
	}
}

func quoteJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
