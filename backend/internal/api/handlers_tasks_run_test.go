package api

// REQ-637-6740/M445-6740 任务运行端点单测：建即跑与启动（SSE 契约、运行前失败补记回执「等你·失败」、
// 绑定会话形态）、确认完成、打回、评论（不触发/触发）、停止、取消、时间线合并、详情回执、会话列表
// 剔除、负责人改绑。智能体不配模型——运行在装配期失败，恰好覆盖「运行前失败」路径；成功路径的
// 状态联动由 chat 包端到端单测（真实装配＋桩模型）覆盖。

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ontoagents/ontoagents/backend/internal/chat"
	"github.com/ontoagents/ontoagents/backend/internal/fsutil"
	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// newTaskRunAPIClient 带 chat.Service（真实运行管线＋任务状态观察器）的最小 Server。
func newTaskRunAPIClient(t *testing.T) (*Server, *http.ServeMux) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	chatSvc := chat.NewService(st, &chat.Assembler{Store: st, CheckPoints: chat.NewMemCheckPointStore()}, nil)
	chatSvc.RunObservers = append(chatSvc.RunObservers, chat.NewTaskRunObserver(st))
	srv := &Server{Store: st, Mux: http.NewServeMux(), Chat: chatSvc}
	srv.registerTaskRoutes()
	srv.Mux.HandleFunc("GET /api/conversations", srv.listConversations)
	return srv, srv.Mux
}

// doRaw 经 mux 发请求，返回状态码、响应头与原始正文（SSE 端点用）。
func doRaw(t *testing.T, mux *http.ServeMux, method, url string, body any) (int, http.Header, string) {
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
	return w.Code, w.Header(), w.Body.String()
}

// expectTaskSSE 发起一次任务运行并断言 SSE 契约：meta 带 task_id，运行前失败以 run.error 事件输出。
func expectTaskSSE(t *testing.T, mux *http.ServeMux, method, url string, body any) string {
	t.Helper()
	code, hdr, raw := doRaw(t, mux, method, url, body)
	if code != http.StatusOK || !strings.HasPrefix(hdr.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("%s %s 应返回 SSE: %d %s %q", method, url, code, hdr.Get("Content-Type"), raw)
	}
	if !strings.Contains(raw, "event: meta") || !strings.Contains(raw, `"task_id"`) {
		t.Fatalf("SSE 首事件应为带 task_id 的 meta: %q", raw)
	}
	if !strings.Contains(raw, "event: run.error") {
		t.Fatalf("运行前失败应以 run.error 事件输出: %q", raw)
	}
	return raw
}

func TestTaskRunAPI(t *testing.T) {
	srv, mux := newTaskRunAPIClient(t)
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
	taskState := func(id string) (string, string) {
		t.Helper()
		got, err := srv.Store.GetTask(id)
		if err != nil {
			t.Fatal(err)
		}
		return got.Status, got.WaitingKind
	}

	// ① 建即跑的前置校验：无成员团队的团队任务 400（REQ-640 起团队任务可运行——运行目标解析失败
	// 仍 400，任务停在 todo 不悬置「进行中」）；相对路径目录 400
	if code, body, _ := do("POST", "/api/tasks", map[string]any{"engineering_id": eng.ID, "title": "团队", "assignee_type": "project", "assignee_id": proj.ID, "start": true}); code != 400 {
		t.Fatalf("建即跑团队任务（无成员）应 400: %d body=%s", code, body)
	}
	if code, _, _ := do("POST", "/api/tasks", map[string]any{"engineering_id": eng.ID, "title": "x", "work_dir": "relative/dir"}); code != 400 {
		t.Fatalf("相对路径目录应 400: %d", code)
	}
	if code, _, got := do("GET", "/api/tasks?engineering_id="+eng.ID, nil); code != 200 || len(arr(got)) != 1 {
		t.Fatalf("团队任务应已建（todo 悬置已避免）: %d %v", code, got)
	} else if obj(arr(got)[0])["status"] != "todo" {
		t.Fatalf("解析失败任务应停在 todo: %v", obj(arr(got)[0]))
	} else {
		// 清掉占位任务再进后续用例
		tid := obj(arr(got)[0])["id"].(string)
		if code, _, _ := do("DELETE", "/api/tasks/"+tid, nil); code != 200 {
			t.Fatalf("占位任务清理应 200: %d", code)
		}
	}

	// ② 建任务（不启动）→ 详情回执：未启动无会话，工程与生效目录就位
	workDir := filepath.Join(t.TempDir(), "task-dir")
	code, _, got := do("POST", "/api/tasks", map[string]any{"engineering_id": eng.ID, "title": "整理周报",
		"description": "汇总进展", "acceptance": []string{"有数据"}, "work_dir": filepath.ToSlash(workDir)})
	if code != 201 {
		t.Fatalf("建任务应 201: %d %v", code, got)
	}
	taskID := obj(got)["id"].(string)
	if code, _, got := do("GET", "/api/tasks/"+taskID, nil); code != 200 {
		t.Fatalf("详情应 200: %d %v", code, got)
	} else {
		d := obj(got)
		c := obj(d["context"])
		if _, has := d["conversation"]; !has || d["conversation"] != nil {
			t.Fatalf("未启动任务 conversation 应为 null: %v", d["conversation"])
		}
		if d["title"] != "整理周报" || d["status"] != "todo" || obj(c["engineering"])["id"] != eng.ID ||
			c["work_dir"] != fsutil.NormalizeDir(workDir) || c["work_dir_effective"] != fsutil.NormalizeDir(workDir) || c["memory_scope"] != "" {
			t.Fatalf("详情回执失真: %v", c)
		}
	}

	// ③ 启动：SSE；运行在装配期失败（未配模型）→ 补记 run.error → 任务等你·失败；绑定会话形态
	raw := expectTaskSSE(t, mux, "POST", "/api/tasks/"+taskID+"/start", nil)
	if !strings.Contains(raw, "run_failed") {
		t.Fatalf("SSE 应含 run_failed 失败事件: %q", raw)
	}
	if status, kind := taskState(taskID); status != store.TaskWaiting || kind != store.WaitFailed {
		t.Fatalf("运行前失败应等你·失败: %s/%s", status, kind)
	}
	task, _ := srv.Store.GetTask(taskID)
	if task.ConversationID == "" {
		t.Fatal("启动后应绑定会话")
	}
	conv, err := srv.Store.GetConversation(task.ConversationID)
	if err != nil {
		t.Fatal(err)
	}
	if conv.Scope != "agent" || conv.AgentID == nil || *conv.AgentID != agent.ID || conv.EngineeringID == nil || *conv.EngineeringID != eng.ID ||
		conv.Title != "整理周报" || conv.TaskID == nil || *conv.TaskID != taskID {
		t.Fatalf("绑定会话形态失真: %+v", conv)
	}
	events, err := srv.Store.ListEvents(conv.ID)
	if err != nil || len(events) != 1 || events[0].Type != "run.error" {
		t.Fatalf("运行前失败应落库一条 run.error: %+v err=%v", events, err)
	}
	logs, _ := srv.Store.ListTaskStatusLogs(taskID)
	if len(logs) != 2 || logs[0].Reason != "started" || logs[0].Actor != "user" || logs[1].Reason != "error" || logs[1].Actor != "system" ||
		logs[1].RunID == "" || logs[1].RunID != events[0].RunID {
		t.Fatalf("状态记录失真: %+v", logs)
	}

	// ④ 会话列表（REQ-663-e3c5/M473-e3c5 反转 124 号 D11 智能体侧）：智能体任务会话默认可见——执行记录
	// 回到执行主体名下；显式 exclude_task_bound=true 才剔除。团队任务会话（scope=project）不受影响照常可见
	if code, _, got := do("GET", "/api/conversations", nil); code != 200 || len(arr(got)) != 2 {
		t.Fatalf("默认列表应含智能体任务会话与团队任务会话（REQ-663）: %d %v", code, got)
	} else {
		n := 0
		for _, c := range arr(got) {
			m := obj(c)
			if m["scope"] == "agent" && m["task_id"] != nil {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("默认列表应恰有 1 条智能体任务会话: n=%d", n)
		}
	}
	if code, _, got := do("GET", "/api/conversations?exclude_task_bound=true", nil); code != 200 {
		t.Fatalf("显式剔除应 200: %d", code)
	} else {
		for _, c := range arr(got) {
			m := obj(c)
			if m["scope"] == "agent" && m["task_id"] != nil {
				t.Fatalf("exclude_task_bound=true 时智能体任务会话应被剔除: %v", m)
			}
		}
		if len(arr(got)) != 1 {
			t.Fatalf("显式剔除后应只剩团队任务会话: n=%d", len(arr(got)))
		}
	}
	// 旧参 include_task_bound=true（REQ-637 时代的「显式包含」）保持等价于默认行为——老调用方不报错
	if code, _, got := do("GET", "/api/conversations?include_task_bound=true", nil); code != 200 || len(arr(got)) != 2 {
		t.Fatalf("include_task_bound=true 应与默认等价（2 条）: %d %v", code, got)
	}

	// ⑤ 详情回执（已启动）：会话随详情返回，记忆作用域=工程
	if code, _, got := do("GET", "/api/tasks/"+taskID, nil); code != 200 || obj(got)["conversation"] == nil {
		t.Fatalf("已启动任务详情应带会话: %d %v", code, got)
	} else if c := obj(obj(got)["context"]); c["memory_scope"] != "engineering" {
		t.Fatalf("智能体任务会话应参与工程记忆: %v", c)
	}

	// ⑥ 失败项的三个动作：确认不可（非待确认交付）；打回可（写意见再跑）；评论触发可
	if code, _, _ := do("POST", "/api/tasks/"+taskID+"/confirm", nil); code != 409 {
		t.Fatalf("等你·失败不可确认完成: %d", code)
	}
	if code, _, _ := do("POST", "/api/tasks/"+taskID+"/reject", map[string]any{"content": "  "}); code != 400 {
		t.Fatalf("空打回意见应 400: %d", code)
	}
	expectTaskSSE(t, mux, "POST", "/api/tasks/"+taskID+"/reject", map[string]any{"content": "请重试，注意先看日志"})
	comments, _ := srv.Store.ListTaskComments(taskID)
	if len(comments) != 1 || comments[0].Content != "请重试，注意先看日志" || comments[0].RunID == "" {
		t.Fatalf("打回意见应落评论并关联运行: %+v", comments)
	}
	logs, _ = srv.Store.ListTaskStatusLogs(taskID)
	if len(logs) != 4 || logs[2].Reason != "rejected" || logs[3].Reason != "error" {
		t.Fatalf("打回后状态记录应 打回→失败: %+v", logs)
	}
	expectTaskSSE(t, mux, "POST", "/api/tasks/"+taskID+"/comments", map[string]any{"content": "补充一点", "trigger": true})
	if code, _, got := do("POST", "/api/tasks/"+taskID+"/comments", map[string]any{"content": "只留评论"}); code != 201 || obj(got)["content"] != "只留评论" || obj(got)["run_id"] != nil { // run_id 空值不出数
		t.Fatalf("不触发的评论应 201 且不关联运行: %d %v", code, got)
	}
	if code, _, _ := do("POST", "/api/tasks/"+taskID+"/comments", map[string]any{"content": ""}); code != 400 {
		t.Fatalf("空评论应 400: %d", code)
	}

	// ⑦ 停止（无活跃运行）：stopped=false；取消：任意状态→已取消，幂等；结束后不再触发运行
	if code, _, got := do("POST", "/api/tasks/"+taskID+"/stop", nil); code != 200 || obj(got)["stopped"] != false {
		t.Fatalf("无运行时停止应 stopped=false: %d %v", code, got)
	}
	if code, _, got := do("POST", "/api/tasks/"+taskID+"/cancel", nil); code != 200 || obj(got)["cancelled"] != true {
		t.Fatalf("取消应 200: %d %v", code, got)
	}
	if status, _ := taskState(taskID); status != store.TaskCancelled {
		t.Fatalf("取消后状态 %s", status)
	}
	if code, _, got := do("POST", "/api/tasks/"+taskID+"/cancel", nil); code != 200 || obj(got)["cancelled"] != true {
		t.Fatalf("重复取消应幂等 200: %d %v", code, got)
	}
	for _, c := range []struct {
		method, path string
		body         any
		want         int
	}{
		{"POST", "/start", nil, 409},
		{"POST", "/reject", map[string]any{"content": "x"}, 409},
		{"POST", "/comments", map[string]any{"content": "x", "trigger": true}, 409},
		{"POST", "/confirm", nil, 409},
	} {
		if code, _, _ := do(c.method, "/api/tasks/"+taskID+c.path, c.body); code != c.want {
			t.Fatalf("已取消任务 %s 应 %d: %d", c.path, c.want, code)
		}
	}
	if code, _, _ := do("POST", "/api/tasks/"+taskID+"/comments", map[string]any{"content": "留个记录"}); code != 201 {
		t.Fatalf("已取消任务仍可只留评论: %d", code)
	}

	// ⑧ 时间线：状态记录＋评论合并，时间倒序
	if code, _, got := do("GET", "/api/tasks/"+taskID+"/timeline", nil); code != 200 {
		t.Fatalf("时间线应 200: %d", code)
	} else {
		// 状态 7 行（started/error/rejected/error/comment/error/cancelled）＋评论 4 行＋运行卡 3 张
		//（REQ-639：每次运行 run.started→run.error 聚合一张）
		items := arr(obj(got)["items"])
		if len(items) != 14 {
			t.Fatalf("时间线条目数应 14: %d %v", len(items), items)
		}
		kinds := map[string]int{}
		parseTS := func(v string) time.Time {
			for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999 -0700 MST"} {
				if ts, err := time.Parse(layout, v); err == nil {
					return ts
				}
			}
			return time.Time{}
		}
		var last time.Time
		for _, it := range items {
			m := obj(it)
			kinds[m["kind"].(string)]++
			ts := parseTS(m["created_at"].(string))
			if !last.IsZero() && !ts.IsZero() && ts.After(last) {
				t.Fatalf("时间线应按时间倒序: %v", items)
			}
			last = ts
			if m["kind"] == "status" && obj(m["status"])["to_status"] == "" {
				t.Fatalf("状态条目缺字段: %v", m)
			}
			if m["kind"] == "comment" && obj(m["comment"])["content"] == "" {
				t.Fatalf("评论条目缺字段: %v", m)
			}
		}
		if kinds["status"] != 7 || kinds["comment"] != 4 || kinds["run"] != 3 {
			t.Fatalf("时间线构成失真: %v", kinds)
		}
		if obj(items[0])["kind"] != "comment" { // 最后一条是「留个记录」
			t.Fatalf("时间线首条应为最新评论: %v", items[0])
		}
	}

	// ⑨ 未知任务：各端点 404
	for _, c := range []struct {
		method, path string
	}{{"POST", "/start"}, {"POST", "/comments"}, {"POST", "/confirm"}, {"POST", "/reject"}, {"POST", "/stop"}, {"POST", "/cancel"}, {"GET", "/timeline"}, {"GET", ""}} {
		if code, _, _ := do(c.method, "/api/tasks/nope"+c.path, map[string]any{"content": "x"}); code != 404 {
			t.Fatalf("未知任务 %s %s 应 404: %d", c.method, c.path, code)
		}
	}
}

// TestTaskRunAPIConfirmAndAssignee 确认完成的门与幂等；待开始任务改负责人带动已绑定会话改绑；
// 已启动任务不改负责人类型；目录校验。
func TestTaskRunAPIConfirmAndAssignee(t *testing.T) {
	srv, mux := newTaskRunAPIClient(t)
	do := func(method, url string, body any) (int, string, any) {
		return doJSON(t, mux, method, url, body)
	}
	agent, _ := srv.Store.CreateAgent(&store.Agent{Name: "执行者"})
	agent2, _ := srv.Store.CreateAgent(&store.Agent{Name: "接手者"})
	eng, _ := srv.Store.CreateEngineering(&store.Engineering{Name: "工程", DefaultAgentID: agent.ID})
	proj, _ := srv.Store.CreateProject(&store.Project{Name: "团队"})

	// 确认门：待开始/进行中不可确认；待确认交付可确认；重复确认幂等
	code, _, got := do("POST", "/api/tasks", map[string]any{"engineering_id": eng.ID, "title": "确认门"})
	if code != 201 {
		t.Fatalf("建任务应 201: %d", code)
	}
	id := obj(got)["id"].(string)
	if code, _, _ := do("POST", "/api/tasks/"+id+"/confirm", nil); code != 409 {
		t.Fatalf("待开始不可确认: %d", code)
	}
	expectTaskSSE(t, mux, "POST", "/api/tasks", map[string]any{"engineering_id": eng.ID, "title": "建即跑", "start": true, "assignee_id": agent.ID})
	if code, _, _ := do("POST", "/api/tasks/"+id+"/confirm", nil); code != 409 {
		t.Fatalf("等你·失败不可确认: %d", code)
	}
	if _, _, err := srv.Store.ApplyTaskEvent(id, store.TaskEvent{Kind: store.EvStart}, store.ActorUser, ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := srv.Store.ApplyTaskEvent(id, store.TaskEvent{Kind: store.EvRunFinished, Reason: store.RunCompleted}, store.ActorSystem, ""); err != nil {
		t.Fatal(err)
	}
	if code, _, got := do("POST", "/api/tasks/"+id+"/confirm", nil); code != 200 || obj(got)["confirmed"] != true || obj(obj(got)["task"])["status"] != store.TaskDone {
		t.Fatalf("待确认交付应可确认: %d %v", code, got)
	}
	if code, _, got := do("POST", "/api/tasks/"+id+"/confirm", nil); code != 200 || obj(got)["confirmed"] != true {
		t.Fatalf("重复确认应幂等: %d %v", code, got)
	}
	if code, _, _ := do("POST", "/api/tasks/"+id+"/start", nil); code != 409 {
		t.Fatalf("已完成任务不可启动: %d", code)
	}
	if code, _, _ := do("POST", "/api/tasks/"+id+"/reject", map[string]any{"content": "x"}); code != 409 {
		t.Fatalf("已完成任务不可打回: %d", code)
	}

	// 建即跑的任务（已绑定会话，等你·失败）：改负责人→会话随之改绑；改负责人类型→400
	tasks, _ := srv.Store.ListTasks(store.TaskFilter{EngineeringID: eng.ID})
	var bound *store.Task
	for _, tk := range tasks {
		if tk.Title == "建即跑" {
			bound = tk
		}
	}
	if bound == nil || bound.ConversationID == "" {
		t.Fatalf("建即跑任务应已绑定会话: %+v", bound)
	}
	if code, _, _ := do("PUT", "/api/tasks/"+bound.ID, map[string]any{"title": "建即跑", "assignee_type": "project", "assignee_id": proj.ID}); code != 400 {
		t.Fatalf("已启动任务不改负责人类型: %d", code)
	}
	// 等你状态不可改负责人（仅待开始可改）——先经状态机回待开始
	if _, _, err := srv.Store.ApplyTaskEvent(bound.ID, store.TaskEvent{Kind: store.EvUserReject}, store.ActorUser, ""); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := do("PUT", "/api/tasks/"+bound.ID, map[string]any{"title": "建即跑", "assignee_id": agent2.ID}); code != 400 {
		t.Fatalf("等你任务改负责人应 400（仅待开始可改）: %d", code)
	}
	// 直接经状态机摆到待开始再改：会话随之改绑
	if _, _, err := srv.Store.ApplyTaskEvent(bound.ID, store.TaskEvent{Kind: store.EvRunFinished, Reason: store.RunStopped}, store.ActorSystem, ""); err != nil {
		t.Fatal(err)
	}
	code, _, got = do("PUT", "/api/tasks/"+bound.ID, map[string]any{"title": "建即跑", "assignee_id": agent2.ID})
	if code != 200 {
		t.Fatalf("待开始任务改负责人应 200: %d %v", code, got)
	}
	if conv, err := srv.Store.GetConversation(bound.ConversationID); err != nil || conv.AgentID == nil || *conv.AgentID != agent2.ID {
		t.Fatalf("改负责人后执行会话应改绑: %+v err=%v", conv, err)
	}
	if code, _, _ := do("PUT", "/api/tasks/"+bound.ID, map[string]any{"title": "建即跑", "work_dir": "rel"}); code != 400 {
		t.Fatalf("更新时相对路径目录应 400: %d", code)
	}
}

// TestTaskTimelineRunAndDeliverable REQ-639-9ff3/M447-9ff3：时间线合并运行卡（run.started→终态聚合，
// 沙箱信封形状同样识别）与交付卡（task.deliverable 单槽、run_id 对上才挂）。
func TestTaskTimelineRunAndDeliverable(t *testing.T) {
	srv, mux := newTaskRunAPIClient(t)
	do := func(method, url string, body any) (int, string, any) {
		return doJSON(t, mux, method, url, body)
	}
	agent, _ := srv.Store.CreateAgent(&store.Agent{Name: "执行者"})
	eng, _ := srv.Store.CreateEngineering(&store.Engineering{Name: "工程", DefaultAgentID: agent.ID})
	code, _, got := do("POST", "/api/tasks", map[string]any{"engineering_id": eng.ID, "title": "时间线"})
	if code != 201 {
		t.Fatalf("建任务应 201: %d", code)
	}
	id := obj(got)["id"].(string)
	// 绑定会话＋运行事件序列（InsertEvent 以 now() 落时——插入序即时间序，首终态=completed）
	task, err := srv.Store.CreateTask(&store.Task{EngineeringID: eng.ID, Title: "占位", AssigneeID: agent.ID})
	if err != nil {
		t.Fatal(err)
	}
	_ = id
	conv, err := srv.Store.CreateConversation(&store.Conversation{Scope: "agent", AgentID: &agent.ID, Title: "t"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := srv.Store.BindTaskConversation(task.ID, conv.ID); err != nil {
		t.Fatal(err)
	}
	conv, _ = srv.Store.GetConversation(conv.ID)
	runID := "run-timeline-1"
	for _, e := range []*store.RunEvent{
		{ConversationID: conv.ID, RunID: runID, Type: "run.started", Data: `{}`},
		{ConversationID: conv.ID, RunID: runID, Type: "run.finished",
			Data: `{"type":"run.finished","run_id":"` + runID + `","data":{"reason":"completed","elapsed_ms":1200,"usage":{"total_tokens":321}}}`},
	} {
		if _, err := srv.Store.InsertEvent(e); err != nil {
			t.Fatal(err)
		}
	}
	// 交付卡：run_id 对上
	if err := srv.Store.SetTaskDeliverable(task.ID, map[string]any{
		"run_id": runID, "summary": "交付摘要", "artifacts": []map[string]any{{"file_id": "f1", "name": "a.md"}},
		"unfinished": []string{}, "unverified": []string{}, "structured": true,
	}); err != nil {
		t.Fatal(err)
	}
	code, _, got = do("GET", "/api/tasks/"+task.ID+"/timeline", nil)
	if code != 200 {
		t.Fatalf("时间线应 200: %d", code)
	}
	items := arr(obj(got)["items"])
	var sawRun, sawDeliverable bool
	for _, it := range items {
		m := obj(it)
		if m["kind"] == "run" {
			sawRun = true
			r := obj(m["run"])
			if r["reason"] != "completed" || r["total_tokens"] != float64(321) || r["elapsed_ms"] != float64(1200) {
				t.Fatalf("运行卡失真（信封内层应解析）: %v", r)
			}
		}
		if m["kind"] == "deliverable" {
			sawDeliverable = true
			d := obj(m["deliverable"])
			if d["summary"] != "交付摘要" || d["structured"] != true {
				t.Fatalf("交付卡失真: %v", d)
			}
		}
	}
	if !sawRun || !sawDeliverable {
		t.Fatalf("时间线应含运行卡与交付卡: run=%v deliverable=%v", sawRun, sawDeliverable)
	}
}
