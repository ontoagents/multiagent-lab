package api

// REQ-636-0ed0/M444-0ed0 REST 单测：①工程路由「正名＋过渡别名」双路径经真实 ServeMux 模式匹配等价；
// ②任务 CRUD 五端点往返与校验；③过渡期 wire 契约——旧 JSON 键仍出数（前端 T3 切换前不断）、
// 任务计数尾列已就位、删工程前置校验经 HTTP 409 透出。

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ontoagents/ontoagents/backend/internal/fsutil"
	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// newEngineeringTaskAPIClient 最小 Server：只挂工程（含过渡别名）与任务两组路由。请求经真实 mux
// 分发——{id} 通配与精确模式的优先级只有走 mux 才测得到（直调 handler 测不到）。
func newEngineeringTaskAPIClient(t *testing.T) (*Server, *http.ServeMux) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	srv := &Server{Store: st, Mux: http.NewServeMux()}
	srv.registerEngineeringRoutes()
	srv.registerTaskRoutes()
	return srv, srv.Mux
}

// doJSON 经 mux 发请求：返回状态码、原始正文与解析后的 JSON（对象→map，数组→切片）。
func doJSON(t *testing.T, mux *http.ServeMux, method, url string, body any) (int, string, any) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(method, url, rd))
	raw := w.Body.String()
	var parsed any
	if strings.HasPrefix(strings.TrimSpace(raw), "[") {
		parsed = []any{}
	} else {
		parsed = map[string]any{}
	}
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
			t.Fatalf("%s %s 返回非 JSON（%d）: %q", method, url, w.Code, raw)
		}
	}
	return w.Code, raw, parsed
}

func obj(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func arr(v any) []any {
	a, _ := v.([]any)
	return a
}

// TestEngineeringRoutesAliasDualPath 正名 /api/engineerings*、/api/projects/{id}/engineering* 与过渡
// 别名 /api/workspaces*、/api/projects/{id}/workspace* 走同一组 handler：同资源读写互通、响应一致。
func TestEngineeringRoutesAliasDualPath(t *testing.T) {
	srv, mux := newEngineeringTaskAPIClient(t)
	do := func(method, url string, body any) (int, string, any) {
		return doJSON(t, mux, method, url, body)
	}

	// ① 建：正名与别名各建一个工程；响应结构一致（去掉易变字段后相同）
	code, _, a := do("POST", "/api/engineerings", map[string]any{"name": "甲工程"})
	if code != 201 {
		t.Fatalf("正名建工程应 201: %d", code)
	}
	code, _, b := do("POST", "/api/workspaces", map[string]any{"name": "乙工程"})
	if code != 201 {
		t.Fatalf("别名建工程应 201: %d", code)
	}
	e1, e2 := obj(a)["id"].(string), obj(b)["id"].(string)
	strip := func(m map[string]any) string {
		for _, k := range []string{"id", "name", "created_at", "updated_at"} {
			delete(m, k)
		}
		out, _ := json.Marshal(m)
		return string(out)
	}
	if shapeA, shapeB := strip(obj(a)), strip(obj(b)); shapeA != shapeB {
		t.Fatalf("正名与别名的建工程响应结构应一致: %s vs %s", shapeA, shapeB)
	}
	// 校验面同构：别名路径同样走 store 校验
	if code, _, got := do("POST", "/api/workspaces", map[string]any{"name": ""}); code != 400 || obj(got)["error"] != "name required" {
		t.Fatalf("别名建工程空名应 400: %d %v", code, got)
	}

	// ② 列表：两条路径同数据；行内带任务计数尾列与过渡计数列
	var ids map[string]bool
	for _, path := range []string{"/api/engineerings", "/api/workspaces"} {
		code, _, got := do("GET", path, nil)
		if code != 200 || len(arr(got)) != 2 {
			t.Fatalf("%s 应 200 且 2 行: %d %v", path, code, got)
		}
		seen := map[string]bool{}
		for _, row := range arr(got) {
			seen[obj(row)["id"].(string)] = true
			for _, k := range []string{"task_active_count", "task_waiting_count", "project_count", "conv_count"} {
				if _, ok := obj(row)[k]; !ok {
					t.Fatalf("%s 行应含计数尾列 %s: %v", path, k, row)
				}
			}
		}
		if ids != nil && (len(seen) != len(ids) || seen[e1] != ids[e1] || seen[e2] != ids[e2]) {
			t.Fatalf("两条路径的列表应一致: %v vs %v", seen, ids)
		}
		ids = seen
	}

	// ③ 单读：同资源两条路径响应逐字节一致；不存在均 404
	_, rawCanonical, _ := do("GET", "/api/engineerings/"+e1, nil)
	_, rawAlias, _ := do("GET", "/api/workspaces/"+e1, nil)
	if rawCanonical != rawAlias {
		t.Fatalf("同资源两条路径单读应逐字节一致: %s vs %s", rawCanonical, rawAlias)
	}
	for _, path := range []string{"/api/engineerings/nope", "/api/workspaces/nope"} {
		if code, _, _ := do("GET", path, nil); code != 404 {
			t.Fatalf("%s 不存在应 404: %d", path, code)
		}
	}

	// ④ 更新互通：正名写、别名读得到；别名写、正名读得到
	if code, _, _ := do("PUT", "/api/engineerings/"+e1, map[string]any{"name": "甲工程·改"}); code != 200 {
		t.Fatalf("正名更新应 200: %d", code)
	}
	if code, _, got := do("GET", "/api/workspaces/"+e1, nil); code != 200 || obj(got)["name"] != "甲工程·改" {
		t.Fatalf("别名应读到正名的写入: %d %v", code, got)
	}
	if code, _, _ := do("PUT", "/api/workspaces/"+e2, map[string]any{"name": "乙工程·改"}); code != 200 {
		t.Fatalf("别名更新应 200: %d", code)
	}
	if code, _, got := do("GET", "/api/engineerings/"+e2, nil); code != 200 || obj(got)["name"] != "乙工程·改" {
		t.Fatalf("正名应读到别名的写入: %d %v", code, got)
	}

	// ⑤ 工程记忆：两条路径同资源读写互通
	if code, _, _ := do("POST", "/api/engineerings/"+e1+"/memories", map[string]any{"content": "一条记忆"}); code != 201 {
		t.Fatalf("正名建记忆应 201: %d", code)
	}
	if code, _, got := do("GET", "/api/workspaces/"+e1+"/memories", nil); code != 200 || len(arr(got)) != 1 {
		t.Fatalf("别名应读到正名的记忆: %d %v", code, got)
	}
	if code, _, _ := do("POST", "/api/workspaces/"+e2+"/memories", map[string]any{"content": "另一条记忆"}); code != 201 {
		t.Fatalf("别名建记忆应 201: %d", code)
	}
	if code, _, got := do("GET", "/api/engineerings/"+e2+"/memories", nil); code != 200 || len(arr(got)) != 1 {
		t.Fatalf("正名应读到别名的记忆: %d %v", code, got)
	}

	// ⑥ 项目归属子路由：正名与别名改的是同一列（REQ-638-cf06 T3 wire 键切换：输出键 engineering_id，
	// 旧键 workspace_id 仅输入别名——别名路径用旧键发送验证别名通道）
	proj, err := srv.Store.CreateProject(&store.Project{Name: "团队"})
	if err != nil {
		t.Fatal(err)
	}
	if code, _, got := do("PUT", "/api/projects/"+proj.ID+"/engineering", map[string]any{"engineering_id": e1}); code != 200 || obj(got)["engineering_id"] != e1 {
		t.Fatalf("正名归属应 200: %d %v", code, got)
	}
	if code, _, got := do("PUT", "/api/projects/"+proj.ID+"/workspace", map[string]any{"workspace_id": e2}); code != 200 || obj(got)["engineering_id"] != e2 {
		t.Fatalf("别名归属（旧键输入）应 200: %d %v", code, got)
	}
	if p, _ := srv.Store.GetProject(proj.ID); p.EngineeringID != e2 {
		t.Fatalf("别名归属应落到同一列: %q", p.EngineeringID)
	}
	if code, _, _ := do("POST", "/api/projects/"+proj.ID+"/workspace/apply", nil); code != 200 {
		t.Fatalf("别名应用到会话应 200: %d", code)
	}
	if code, _, got := do("POST", "/api/projects/"+proj.ID+"/engineering/apply", nil); code != 200 || obj(got)["updated"] != float64(0) {
		t.Fatalf("正名应用到会话应 200 且幂等: %d %v", code, got)
	}

	// ⑦ REQ-583 直挂追赶两端点：两条路径同数据
	_, rc, _ := do("GET", "/api/engineerings/"+e1+"/direct-defaults-count", nil)
	_, ra, _ := do("GET", "/api/workspaces/"+e1+"/direct-defaults-count", nil)
	if rc != ra || !strings.Contains(rc, `"total":0`) {
		t.Fatalf("count 两路径应一致: %s vs %s", rc, ra)
	}
	if code, _, _ := do("POST", "/api/workspaces/"+e1+"/apply", nil); code != 200 {
		t.Fatalf("别名追赶应 200: %d", code)
	}
	if code, _, _ := do("POST", "/api/engineerings/"+e1+"/apply", nil); code != 200 {
		t.Fatalf("正名追赶应 200: %d", code)
	}

	// ⑧ 删除互通：别名删、正名 404；反之亦然。有未完结任务 409 且带数量
	task, err := srv.Store.CreateTask(&store.Task{EngineeringID: e1, Title: "未完结", AssigneeType: store.AssigneeProject, AssigneeID: proj.ID})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/engineerings/" + e1, "/api/workspaces/" + e1} {
		if code, _, got := do("DELETE", path, nil); code != 409 || !strings.Contains(obj(got)["error"].(string), "1 unfinished") {
			t.Fatalf("%s 有未完结任务应 409: %d %v", path, code, got)
		}
	}
	if _, _, err := srv.Store.ApplyTaskEvent(task.ID, store.TaskEvent{Kind: store.EvUserCancel}, "user", ""); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := do("DELETE", "/api/workspaces/"+e1, nil); code != 200 {
		t.Fatalf("别名删除应 200: %d", code)
	}
	if code, _, _ := do("GET", "/api/engineerings/"+e1, nil); code != 404 {
		t.Fatalf("别名删后正名应 404: %d", code)
	}
	if code, _, _ := do("DELETE", "/api/engineerings/"+e2, nil); code != 200 {
		t.Fatalf("正名删除应 200: %d", code)
	}
	if code, _, _ := do("GET", "/api/workspaces/"+e2, nil); code != 404 {
		t.Fatalf("正名删后别名应 404: %d", code)
	}
}

// TestTaskAPI 任务 CRUD 五端点：往返、缺省、校验、过滤与删除保护。
func TestTaskAPI(t *testing.T) {
	srv, mux := newEngineeringTaskAPIClient(t)
	do := func(method, url string, body any) (int, string, any) {
		return doJSON(t, mux, method, url, body)
	}
	agent, err := srv.Store.CreateAgent(&store.Agent{Name: "执行者"})
	if err != nil {
		t.Fatal(err)
	}
	eng, err := srv.Store.CreateEngineering(&store.Engineering{Name: "工程", DefaultAgentID: agent.ID})
	if err != nil {
		t.Fatal(err)
	}
	proj, err := srv.Store.CreateProject(&store.Project{Name: "团队"})
	if err != nil {
		t.Fatal(err)
	}

	// 建：201；状态恒 todo；负责人缺省=工程默认智能体；载荷里的 status/parent_id 等保留字段不可经 API 写入
	code, _, got := do("POST", "/api/tasks", map[string]any{
		"engineering_id": eng.ID, "title": "写周报", "description": "汇总进展",
		"acceptance": []string{"有数据"}, "work_dir": "D:/work", "status": "done", "conversation_id": "c_x", "wake_count": 9,
	})
	if code != 201 {
		t.Fatalf("建任务应 201: %d %v", code, got)
	}
	taskID, _ := obj(got)["id"].(string)
	if obj(got)["status"] != "todo" || obj(got)["assignee_type"] != "agent" || obj(got)["assignee_id"] != agent.ID ||
		obj(got)["confirm_mode"] != "manual" || obj(got)["conversation_id"] != "" || obj(got)["wake_count"] != float64(0) ||
		len(obj(got)["acceptance"].([]any)) != 1 || obj(got)["work_dir"] != fsutil.NormalizeDir("D:/work") { // REQ-637：入库前归一化
		t.Fatalf("建任务往返失真: %v", got)
	}
	if code, _, _ := do("POST", "/api/tasks", map[string]any{"engineering_id": eng.ID, "title": "团队任务",
		"assignee_type": "project", "assignee_id": proj.ID, "confirm_mode": "auto"}); code != 201 {
		t.Fatalf("建团队任务应 201: %d", code)
	}
	// 校验：工程不存在 404；空标题/负责人不存在/类型非法/确认模式非法 400
	for name, body := range map[string]map[string]any{
		"工程不存在":   {"engineering_id": "nope", "title": "x"},
		"空标题":     {"engineering_id": eng.ID, "title": " "},
		"负责人不存在":  {"engineering_id": eng.ID, "title": "x", "assignee_id": "nope"},
		"负责人类型非法": {"engineering_id": eng.ID, "title": "x", "assignee_type": "team"},
		"确认模式非法":  {"engineering_id": eng.ID, "title": "x", "confirm_mode": "never"},
	} {
		want := 400
		if name == "工程不存在" {
			want = 404
		}
		if code, _, g := do("POST", "/api/tasks", body); code != want || obj(g)["error"] == "" {
			t.Fatalf("%s应 %d 带错误文案: %d %v", name, want, code, g)
		}
	}
	if code, _, _ := do("POST", "/api/tasks", map[string]any{"engineering_id": eng.ID, "assignee_id": agent.ID}); code != 400 {
		t.Fatalf("空标题应 400: %d", code)
	}

	// 列表：过滤与看板口径
	code, _, list := do("GET", "/api/tasks?engineering_id="+eng.ID, nil)
	if code != 200 || len(arr(list)) != 2 {
		t.Fatalf("列表应 2 行: %d %v", code, list)
	}
	if code, _, got := do("GET", "/api/tasks?engineering_id="+eng.ID+"&status=in_progress", nil); code != 200 || len(arr(got)) != 0 {
		t.Fatalf("按状态过滤失真: %d %v", code, got)
	}
	if code, _, got := do("GET", "/api/tasks?q="+url.QueryEscape("周报"), nil); code != 200 || len(arr(got)) != 1 || obj(arr(got)[0])["id"] != taskID {
		t.Fatalf("搜索失真: %d %v", code, got)
	}
	if code, _, got := do("GET", "/api/tasks?assignee_id="+proj.ID, nil); code != 200 || len(arr(got)) != 1 {
		t.Fatalf("按负责人过滤失真: %d %v", code, got)
	}
	// 子任务：默认不出现在看板列表；parent_id 取子任务；top=false 取全部
	kid, err := srv.Store.CreateTask(&store.Task{EngineeringID: eng.ID, Title: "子任务", ParentID: taskID, AssigneeID: agent.ID})
	if err != nil {
		t.Fatal(err)
	}
	if code, _, got := do("GET", "/api/tasks?engineering_id="+eng.ID, nil); code != 200 || len(arr(got)) != 2 {
		t.Fatalf("看板列表不应含子任务: %d %v", code, got)
	}
	if code, _, got := do("GET", "/api/tasks?parent_id="+taskID, nil); code != 200 || len(arr(got)) != 1 || obj(arr(got)[0])["id"] != kid.ID {
		t.Fatalf("子任务过滤失真: %d %v", code, got)
	}
	if code, _, got := do("GET", "/api/tasks?engineering_id="+eng.ID+"&top=false", nil); code != 200 || len(arr(got)) != 3 {
		t.Fatalf("全量列表失真: %d %v", code, got)
	}

	// 详情：200 / 不存在 404
	if code, _, got := do("GET", "/api/tasks/"+taskID, nil); code != 200 || obj(got)["title"] != "写周报" {
		t.Fatalf("详情失真: %d %v", code, got)
	}
	if code, _, _ := do("GET", "/api/tasks/nope", nil); code != 404 {
		t.Fatalf("详情不存在应 404: %d", code)
	}

	// 更新：200 全量覆盖；负责人缺省不改；空标题 400；不存在 404
	code, _, got = do("PUT", "/api/tasks/"+taskID, map[string]any{"title": "写月报", "acceptance": []string{"含图表"}})
	if code != 200 || obj(got)["title"] != "写月报" || obj(got)["description"] != "" || obj(got)["work_dir"] != "" ||
		len(obj(got)["acceptance"].([]any)) != 1 || obj(got)["assignee_id"] != agent.ID || obj(got)["status"] != "todo" {
		t.Fatalf("更新往返失真: %d %v", code, got)
	}
	if code, _, got := do("PUT", "/api/tasks/"+taskID, map[string]any{"title": "x", "assignee_id": proj.ID, "assignee_type": "project"}); code != 200 || obj(got)["assignee_id"] != proj.ID {
		t.Fatalf("todo 任务改负责人应生效: %d %v", code, got)
	}
	if code, _, _ := do("PUT", "/api/tasks/"+taskID, map[string]any{"title": ""}); code != 400 {
		t.Fatalf("更新空标题应 400: %d", code)
	}
	if code, _, _ := do("PUT", "/api/tasks/nope", map[string]any{"title": "x"}); code != 404 {
		t.Fatalf("更新不存在应 404: %d", code)
	}

	// 删除：200；删后 404；不存在 404
	if code, _, got := do("DELETE", "/api/tasks/"+kid.ID, nil); code != 200 || obj(got)["ok"] != "1" {
		t.Fatalf("删除应 200: %d %v", code, got)
	}
	if code, _, _ := do("GET", "/api/tasks/"+kid.ID, nil); code != 404 {
		t.Fatalf("删后应 404: %d", code)
	}
	if code, _, _ := do("DELETE", "/api/tasks/nope", nil); code != 404 {
		t.Fatalf("删不存在应 404: %d", code)
	}
}

// TestTaskDeleteBlockedWhileRunning 进行中/等你的任务不可删——先取消（停止活跃运行随 REQ-637）。
func TestTaskDeleteBlockedWhileRunning(t *testing.T) {
	srv, mux := newEngineeringTaskAPIClient(t)
	agent, err := srv.Store.CreateAgent(&store.Agent{Name: "a"})
	if err != nil {
		t.Fatal(err)
	}
	eng, err := srv.Store.CreateEngineering(&store.Engineering{Name: "e", DefaultAgentID: agent.ID})
	if err != nil {
		t.Fatal(err)
	}
	code, _, got := doJSON(t, mux, "POST", "/api/tasks", map[string]any{"engineering_id": eng.ID, "title": "跑着"})
	if code != 201 {
		t.Fatalf("建任务应 201: %d %v", code, got)
	}
	id := obj(got)["id"].(string)
	if _, _, err := srv.Store.ApplyTaskEvent(id, store.TaskEvent{Kind: store.EvStart}, "user", ""); err != nil {
		t.Fatal(err)
	}
	if code, _, got := doJSON(t, mux, "DELETE", "/api/tasks/"+id, nil); code != 409 {
		t.Fatalf("进行中任务删除应 409: %d %v", code, got)
	}
}
