package api

// REQ-657-2230/M465-2230 过程视图接口单测（场景方案 §5.4 测试清单的接口层部分）：聚合视图回执、合并事件的
// 过滤与分页参数、导出闸（未了结 409）与导出信封（可被既有「导入回放」的校验接受：format 标识、数值
// format_version、非空 events）。

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// processAPIClient 四节点计划全部落实：父任务与设计节点各绑定会话并落了事件；其余节点待开始。
func processAPIClient(t *testing.T) (*Server, func(method, url string, body any) (int, string, any), *store.Task, map[string]*store.Task) {
	t.Helper()
	srv, mux := newTaskRunAPIClient(t)
	st := srv.Store
	agent, err := st.CreateAgent(&store.Agent{Name: "编排者-" + store.NewID()[:6]})
	if err != nil {
		t.Fatal(err)
	}
	eng, err := st.CreateEngineering(&store.Engineering{Name: "过程工程-" + store.NewID()[:6], DefaultAgentID: agent.ID})
	if err != nil {
		t.Fatal(err)
	}
	parent, err := st.CreateTask(&store.Task{EngineeringID: eng.ID, Title: "交付", AssigneeID: agent.ID})
	if err != nil {
		t.Fatal(err)
	}
	plan := depPlanAPI()
	if err := st.SetTaskPlan(parent.ID, plan); err != nil {
		t.Fatal(err)
	}
	var refs []store.PlanNodeRef
	for i := range plan.Stages {
		for j := range plan.Stages[i].Subtasks {
			refs = append(refs, store.PlanNodeRef{Stage: i, Index: j})
		}
	}
	rows, err := st.FulfilPlanNodes(parent.ID, plan, refs)
	if err != nil {
		t.Fatal(err)
	}
	tasks := map[string]*store.Task{}
	for i, id := range []string{"design", "dev-a", "dev-b", "verify"} {
		tasks[id] = rows[i]
	}
	bind := func(tk *store.Task) string {
		aid := agent.ID
		conv, err := st.CreateConversation(&store.Conversation{AgentID: &aid, Title: "会话-" + tk.Title, Scope: "agent"})
		if err != nil {
			t.Fatal(err)
		}
		if _, bound, err := st.BindTaskConversation(tk.ID, conv.ID); err != nil || !bound {
			t.Fatalf("绑定会话失败: %v %v", err, bound)
		}
		return conv.ID
	}
	ins := func(conv, run, typ, data string) {
		if _, err := st.InsertEvent(&store.RunEvent{ConversationID: conv, RunID: run, Type: typ, Data: data, SchemaVersion: 2}); err != nil {
			t.Fatal(err)
		}
	}
	ins(bind(parent), "p1", "run.started", `{}`)
	dconv := bind(tasks["design"])
	ins(dconv, "d1", "run.started", `{}`)
	ins(dconv, "d1", "tool.call", `{"agent":"甲","name":"read_file"}`)
	ins(dconv, "d1", "model.step", `{}`)
	ins(dconv, "d1", "run.finished", `{"reason":"completed","elapsed_ms":1200,"usage_by_agent":[{"agent":"甲","total_tokens":700}]}`)
	return srv, func(method, url string, body any) (int, string, any) { return doJSON(t, mux, method, url, body) }, parent, tasks
}

// obj 取 JSON 对象的子对象。
func procObj(t *testing.T, m any, key string) map[string]any {
	t.Helper()
	v, _ := m.(map[string]any)[key].(map[string]any)
	if v == nil {
		t.Fatalf("回执缺对象字段 %s: %v", key, m)
	}
	return v
}

func num(m map[string]any, key string) float64 {
	v, _ := m[key].(float64)
	return v
}

func TestTaskProcessEndpoints(t *testing.T) {
	_, do, parent, tasks := processAPIClient(t)
	base := "/api/tasks/" + parent.ID
	// 聚合视图
	code, _, body := do("GET", base+"/process", nil)
	if code != 200 {
		t.Fatalf("process 应 200: %d %s", code, body)
	}
	m := body.(map[string]any)
	nodes, _ := m["nodes"].([]any)
	stages, _ := m["stages"].([]any)
	metrics := procObj(t, m, "metrics")
	orch := procObj(t, m, "orchestrator")
	if m["task_id"] != parent.ID || len(nodes) != 4 || len(stages) != 3 {
		t.Fatalf("process 回执失真: %v", m)
	}
	if num(metrics, "run_count") != 2 || num(metrics, "event_count") != 2 || num(m, "event_count") != 5 || num(m, "key_event_count") != 4 {
		t.Fatalf("聚合指标失真: %v %v", metrics, m)
	}
	if orch["id"] != store.ProcessOrchestratorNode || num(orch, "run_count") != 1 {
		t.Fatalf("编排器行失真: %v", orch)
	}
	design, _ := nodes[0].(map[string]any)
	if design["id"] != "design" || design["state"] != store.TaskTodo || num(design, "run_count") != 1 || num(design, "total_tokens") != 700 || num(design, "event_count") != 4 {
		t.Fatalf("设计节点行失真: %v", design)
	}
	// JSON 键名契约（前端类型按此取值）
	if _, ok := design["depends_on"]; ok {
		t.Fatalf("没有依赖的节点不应带 depends_on 键: %v", design)
	}
	if m["exportable"] != false || m["export_blocked_reason"] == "" {
		t.Fatalf("未了结不应可导出: %v", m)
	}
	// 合并事件：默认关键类型
	code, _, body = do("GET", base+"/process/events", nil)
	if code != 200 || num(body.(map[string]any), "total") != 4 {
		t.Fatalf("events 应 200 且 4 条关键事件: %d %v", code, body)
	}
	items, _ := body.(map[string]any)["items"].([]any)
	// 每条事件都标了所属任务与节点，事件字段原样（schema_version 透传）
	seenOrch, seenDesign := false, false
	for _, it := range items {
		e := it.(map[string]any)
		if e["schema_version"] != float64(2) || e["id"] == "" || e["created_at"] == "" || e["conversation_id"] == "" || e["run_id"] != "d1" && e["run_id"] != "p1" {
			t.Fatalf("事件字段失真: %v", e)
		}
		switch e["node_id"] {
		case store.ProcessOrchestratorNode:
			seenOrch = e["node_title"] == store.ProcessOrchestratorTitle && e["task_id"] == parent.ID
		case "design":
			seenDesign = e["node_title"] == "设计说明" && e["task_id"] == tasks["design"].ID
		default:
			t.Fatalf("出现没有节点标注的事件: %v", e)
		}
	}
	if !seenOrch || !seenDesign {
		t.Fatalf("合并事件应覆盖编排器与设计节点: %v", items)
	}
	// 全量与类型前缀
	if code, _, body = do("GET", base+"/process/events?all=1", nil); code != 200 || num(body.(map[string]any), "total") != 5 {
		t.Fatalf("all=1 应 5 条: %d %v", code, body)
	}
	if code, _, body = do("GET", base+"/process/events?types=tool.", nil); code != 200 || num(body.(map[string]any), "total") != 1 {
		t.Fatalf("types=tool. 应 1 条: %d %v", code, body)
	}
	// 按节点与编排器
	if code, _, body = do("GET", base+"/process/events?node=design", nil); code != 200 || num(body.(map[string]any), "total") != 3 {
		t.Fatalf("node=design 应 3 条: %d %v", code, body)
	}
	if code, _, body = do("GET", base+"/process/events?node="+store.ProcessOrchestratorNode, nil); code != 200 || num(body.(map[string]any), "total") != 1 {
		t.Fatalf("node=__parent 应 1 条: %d %v", code, body)
	}
	// 分页：单页上限与越界
	if code, _, body = do("GET", base+"/process/events?limit=99999", nil); code != 200 || num(body.(map[string]any), "limit") != float64(store.ProcessEventMaxLimit) {
		t.Fatalf("limit 应被钳到上限: %d %v", code, body)
	}
	if code, _, body = do("GET", base+"/process/events?offset=4", nil); code != 200 || len(body.(map[string]any)["items"].([]any)) != 0 {
		t.Fatalf("越界页应为空: %d %v", code, body)
	}
	// 未知任务
	if code, _, _ = do("GET", "/api/tasks/nope/process", nil); code != 404 {
		t.Fatalf("未知任务应 404: %d", code)
	}
}

func TestTaskProcessExport(t *testing.T) {
	srv, do, parent, tasks := processAPIClient(t)
	base := "/api/tasks/" + parent.ID
	// 未了结：409 人话，且原因与聚合视图一致
	code, _, body := do("GET", base+"/process/export", nil)
	if code != 409 || !strings.Contains(body.(map[string]any)["error"].(string), "尚未了结") {
		t.Fatalf("未了结导出应 409: %d %v", code, body)
	}
	// 剩余节点全部取消——全部节点终态，可导出
	for _, id := range []string{"design", "dev-a", "dev-b", "verify"} {
		if _, _, err := srv.Store.ApplyTaskEvent(tasks[id].ID, store.TaskEvent{Kind: store.EvUserCancel}, store.ActorUser, ""); err != nil {
			t.Fatal(err)
		}
	}
	code, raw, body := do("GET", base+"/process/export", nil)
	if code != 200 {
		t.Fatalf("了结后导出应 200: %d %s", code, raw)
	}
	// 信封沿 ontoagents-replay v1：既有「导入回放」的三项校验（format 标识／数值 format_version≤1／非空 events）
	env := body.(map[string]any)
	if env["format"] != "ontoagents-replay" {
		t.Fatalf("format 标识失真: %v", env["format"])
	}
	fv, ok := env["format_version"].(float64)
	if !ok || fv != 1 || fv > 1 {
		t.Fatalf("format_version 应为数值 1: %v", env["format_version"])
	}
	evs, _ := env["events"].([]any)
	if len(evs) != 5 {
		t.Fatalf("events 应为全家全量 5 条: %d", len(evs))
	}
	src := procObj(t, env, "source")
	if src["task_id"] != parent.ID || src["title"] != parent.Title || src["scope"] != "task_process" {
		t.Fatalf("source 应带任务 id 与标题: %v", src)
	}
	if nodes, _ := env["nodes"].([]any); len(nodes) != 4 {
		t.Fatalf("信封应附节点表: %d", len(nodes))
	}
	// REQ-669 迭代：信封补齐过程视图的对等数据面——阶段表/编排器卡/事件计数
	if stages, _ := env["stages"].([]any); len(stages) == 0 {
		t.Fatalf("信封应附阶段表: %v", env["stages"])
	}
	orch, ok := env["orchestrator"].(map[string]any)
	if !ok || orch["id"] != store.ProcessOrchestratorNode {
		t.Fatalf("信封应附编排器卡: %v", env["orchestrator"])
	}
	if num(env, "event_count") != 5 || num(env, "key_event_count") < 1 {
		t.Fatalf("信封应附事件计数: event_count=%v key_event_count=%v", env["event_count"], env["key_event_count"])
	}
	fid := procObj(t, env, "fidelity")
	if num(fid, "event_count") != 5 || num(fid, "runs") != 2 || num(fid, "unfinished_runs") != 1 || fid["model_step"] != true || fid["message_delta"] != false {
		t.Fatalf("保真度声明失真: %v", fid)
	}
	// 导出文件里的事件带所属节点（回放抽屉据此标注），字段名与前端事件 DTO 一致（原字段＋node_id／node_title／task_id）
	var file struct {
		Events []struct {
			ID        string `json:"id"`
			Type      string `json:"type"`
			CreatedAt string `json:"created_at"`
			NodeID    string `json:"node_id"`
			NodeTitle string `json:"node_title"`
			TaskID    string `json:"task_id"`
		} `json:"events"`
	}
	if err := json.Unmarshal([]byte(raw), &file); err != nil {
		t.Fatalf("导出文件不是合法 JSON: %v", err)
	}
	seenOrch := false
	for _, e := range file.Events {
		if e.ID == "" || e.CreatedAt == "" || e.NodeID == "" || e.NodeTitle == "" || e.TaskID == "" {
			t.Fatalf("导出事件缺字段: %+v", e)
		}
		seenOrch = seenOrch || e.NodeID == store.ProcessOrchestratorNode
	}
	if !seenOrch {
		t.Fatalf("导出文件应含编排器的运行: %+v", file.Events)
	}
}
