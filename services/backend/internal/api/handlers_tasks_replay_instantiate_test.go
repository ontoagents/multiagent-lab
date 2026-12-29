package api

// REQ-671-220a 回放实例化单测：导出信封 task_meta（任务面＋负责人注册表＋技能名）与
// POST /api/tasks/from-replay 薄端点（建 todo 副本＋落计划：机制校验/补缺省标识/清来源落实回写/
// 计划负责人本地存在性复核）。

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// replayPlanArgs plan_propose 事件 arguments 形状的计划（字段名与 StagePlan 对齐）——含一条来源环境的
// 落实回写（task_id/launched/skipped），实例化必须清掉；一条带负责人（须为本地实体）。
func replayPlanArgs(assigneeID string) map[string]any {
	sub := func(id, title string, deps []string, aid string) map[string]any {
		m := map[string]any{"title": title, "id": id, "goal": "产出 " + title, "acceptance": []string{"有产出"}}
		if len(deps) > 0 {
			m["depends_on"] = deps
		}
		if aid != "" {
			m["assignee_type"] = "agent"
			m["assignee_id"] = aid
		}
		return m
	}
	devA := sub("dev-a", "开发A", []string{"design"}, assigneeID)
	devA["task_id"] = "source-env-task-row"
	devA["launched"] = true
	return map[string]any{
		"complexity": "high", "split": true, "skill_id": "src-env-skill",
		"stages": []any{
			map[string]any{"name": "设计", "gate": "confirm", "subtasks": []any{sub("design", "设计说明", nil, "")}},
			map[string]any{"name": "开发", "gate": "confirm", "subtasks": []any{devA, sub("dev-b", "开发B", []string{"design"}, "")}},
		},
	}
}

func TestTaskFromReplayInstantiate(t *testing.T) {
	srv, do, parent, tasks := processAPIClient(t)
	agent := parent.AssigneeID
	// 建任务：带 plan_propose 形状的计划＋一个未带缺省标识的子任务（NormalizePlan 补齐）＋来源落实回写
	code, raw, body := do("POST", "/api/tasks/from-replay", map[string]any{
		"engineering_id": parent.EngineeringID,
		"title":          "复现：交付",
		"description":    "来自回放文件",
		"acceptance":     []string{"可运行"},
		"assignee_type":  "agent",
		"assignee_id":    agent,
		"skill_id":       "",
		"plan":           replayPlanArgs(agent),
	})
	if code != 201 {
		t.Fatalf("实例化应 201: %d %s %v", code, raw, body)
	}
	created := body.(map[string]any)
	if created["status"] != store.TaskTodo || created["waiting_kind"] != "" {
		t.Fatalf("实例化应为待启动副本: %v %v", created["status"], created["waiting_kind"])
	}
	if created["conversation_id"] != nil && created["conversation_id"] != "" {
		t.Fatalf("未启动不应绑定会话: %v", created["conversation_id"])
	}
	var plan store.StagePlan
	planRaw, _ := json.Marshal(created["plan"])
	if err := json.Unmarshal(planRaw, &plan); err != nil {
		t.Fatalf("计划应可解析: %v %v", err, created["plan"])
	}
	if !plan.Split || len(plan.Stages) != 2 || len(plan.Stages[1].Subtasks) != 2 {
		t.Fatalf("计划应按原文落库: %+v", plan)
	}
	devA := plan.Stages[1].Subtasks[0]
	if devA.TaskID != "" || devA.Launched || devA.Skipped {
		t.Fatalf("来源环境的落实回写应被清掉: %+v", devA)
	}
	if devA.AssigneeID != agent {
		t.Fatalf("映射后的负责人应落计划: %+v", devA)
	}
	if devA.ID == "" || plan.Stages[0].Subtasks[0].ID == "" {
		t.Fatalf("缺省标识应补齐: %+v %+v", plan.Stages[0].Subtasks[0], devA)
	}
	// 机制校验：goal 为空 → 400 人话
	bad := replayPlanArgs(agent)
	stg0 := bad["stages"].([]any)[0].(map[string]any)
	stg0["subtasks"].([]any)[0].(map[string]any)["goal"] = ""
	code, _, body = do("POST", "/api/tasks/from-replay", map[string]any{
		"engineering_id": parent.EngineeringID, "title": "x", "assignee_id": agent, "plan": bad,
	})
	if code != 400 || !strings.Contains(body.(map[string]any)["error"].(string), "goal") {
		t.Fatalf("非法计划应 400 人话: %d %v", code, body)
	}
	// 计划负责人不在本地 → 400 人话点名阶段/子任务
	ghost := replayPlanArgs("no-such-agent")
	code, _, body = do("POST", "/api/tasks/from-replay", map[string]any{
		"engineering_id": parent.EngineeringID, "title": "x", "assignee_id": agent, "plan": ghost,
	})
	if code != 400 || !strings.Contains(body.(map[string]any)["error"].(string), "阶段 2 子任务 1") {
		t.Fatalf("计划负责人缺失应 400 人话: %d %v", code, body)
	}
	// 实例化的副本与原任务生命线无关：原任务与其子任务不受影响
	if got, err := srv.Store.GetTask(tasks["design"].ID); err != nil || got.ParentID != parent.ID {
		t.Fatalf("原子任务不应受影响: %v %v", err, got)
	}
}

func TestTaskProcessExportTaskMeta(t *testing.T) {
	srv, do, parent, tasks := processAPIClient(t)
	// 给父任务补任务面：描述/验收/技能（同名重映射键）——计划节点负责人注册表取自计划＋父任务负责人
	sk, err := srv.Store.CreateSkill(&store.Skill{Name: "软件交付工作流", Instruction: "编排参照", Kind: ""})
	if err != nil {
		t.Fatal(err)
	}
	parent, err = srv.Store.GetTask(parent.ID) // 重取最新行（UpdateTask 以 updated_at 为乐观锁基线）
	if err != nil {
		t.Fatal(err)
	}
	parent.Description = "整理季度资料"
	parent.Acceptance = []string{"报告生成"}
	parent.WorkDir = "/tmp/replay-src"
	parent.SkillID = sk.ID
	if _, err := srv.Store.UpdateTask(parent); err != nil {
		t.Fatal(err)
	}
	// 剩余节点全部终态（沿既有导出闸夹具——tasks 以节点 id 索引子任务行）
	for _, id := range []string{"design", "dev-a", "dev-b", "verify"} {
		if _, _, err := srv.Store.ApplyTaskEvent(tasks[id].ID, store.TaskEvent{Kind: store.EvUserCancel}, store.ActorUser, ""); err != nil {
			t.Fatal(err)
		}
	}
	code, raw, body := do("GET", "/api/tasks/"+parent.ID+"/process/export", nil)
	if code != 200 {
		t.Fatalf("导出应 200: %d %s", code, raw)
	}
	env := body.(map[string]any)
	tm, ok := env["task_meta"].(map[string]any)
	if !ok {
		t.Fatalf("信封应带 task_meta: %v", env["task_meta"])
	}
	if tm["description"] != "整理季度资料" || tm["work_dir"] != "/tmp/replay-src" || tm["skill_name"] != "软件交付工作流" {
		t.Fatalf("task_meta 任务面失真: %v", tm)
	}
	if acc, _ := tm["acceptance"].([]any); len(acc) != 1 {
		t.Fatalf("task_meta 验收失真: %v", tm["acceptance"])
	}
	pa, ok := tm["parent_assignee"].(map[string]any)
	if !ok || pa["assignee_id"] != parent.AssigneeID {
		t.Fatalf("task_meta 应带父任务负责人: %v", tm["parent_assignee"])
	}
	refs, _ := tm["assignees"].([]any)
	if len(refs) != 1 {
		t.Fatalf("负责人注册表应去重为一行（夹具计划无节点负责人）: %v", refs)
	}
	row := refs[0].(map[string]any)
	if row["parent"] != true || row["name"] == "" {
		t.Fatalf("注册表行应带 parent 标注与现名: %v", row)
	}
}
