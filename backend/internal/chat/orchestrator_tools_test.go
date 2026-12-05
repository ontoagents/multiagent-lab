package chat

// REQ-642-c3b2/M450-c3b2 编排器工具单测：plan_propose 落计划＋父任务转等裁决；subtask_create 只落实
// 前沿阶段（越界/重复阶段退回）＋启动回调；deliverable_read 读交付摘要。

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	einotool "github.com/cloudwego/eino/components/tool"

	"github.com/ontoagents/ontoagents/backend/internal/store"
)

func orchFixture(t *testing.T) (*store.Store, *store.Task) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "orch.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	agent, _ := st.CreateAgent(&store.Agent{Name: "编排者"})
	eng, _ := st.CreateEngineering(&store.Engineering{Name: "分层工程", DefaultAgentID: agent.ID})
	parent, err := st.CreateTask(&store.Task{EngineeringID: eng.ID, Title: "父任务", AssigneeID: agent.ID})
	if err != nil {
		t.Fatal(err)
	}
	return st, parent
}

func invokeTool(t *testing.T, tl einotool.BaseTool, args string) string {
	t.Helper()
	inv, ok := tl.(interface {
		InvokableRun(ctx context.Context, argumentsInJSON string, opts ...einotool.Option) (string, error)
	})
	if !ok {
		t.Fatal("工具未实现 InvokableRun")
	}
	out, err := inv.InvokableRun(context.Background(), args)
	if err != nil {
		t.Fatalf("工具调用失败: %v", err)
	}
	return out
}

func toolByName(t *testing.T, tools []einotool.BaseTool, name string) einotool.BaseTool {
	t.Helper()
	ctx := context.Background()
	for _, tl := range tools {
		if ti, err := tl.Info(ctx); err == nil && ti != nil && ti.Name == name {
			return tl
		}
	}
	t.Fatalf("缺工具 %s", name)
	return nil
}

func TestOrchestratorTools(t *testing.T) {
	st, parent := orchFixture(t)
	fired := 0
	tools := orchestratorTools(OrchestratorToolDeps{Store: st, TaskID: parent.ID,
		OnSubtasksCreated: func(created []*store.Task) { fired += len(created) }})

	// plan_propose：落计划＋父任务转等你·裁决
	out := invokeTool(t, toolByName(t, tools, "plan_propose"), `{"complexity":"high","split":true,"stages":[
		{"name":"分析","gate":"confirm","subtasks":[{"title":"a","goal":"ga","acceptance":["ac"]}]},
		{"name":"验收","gate":"auto","subtasks":[{"title":"b","goal":"gb","acceptance":["ac"]}]}]}`)
	if strings.Contains(out, "error") {
		t.Fatalf("合法计划不应报错: %s", out)
	}
	if !strings.Contains(out, "路线图已提交") {
		t.Fatalf("回执失真: %s", out)
	}
	if got, _ := st.GetTask(parent.ID); got.Status != store.TaskWaiting || got.WaitingKind != store.WaitDecision {
		t.Fatalf("提交计划后父任务应等你·裁决: %s/%s", got.Status, got.WaitingKind)
	}
	// plan_propose 不合规 → 人话错误退回
	out = invokeTool(t, toolByName(t, tools, "plan_propose"), `{"complexity":"high","split":true,"stages":[
		{"name":"坏","gate":"never","subtasks":[{"title":"a","goal":"ga","acceptance":["ac"]}]}]}`)
	if !strings.Contains(out, "非法") {
		t.Fatalf("非法 gate 应退回: %s", out)
	}

	// subtask_create：只落实前沿阶段（阶段 1）；落实即回调启动
	out = invokeTool(t, toolByName(t, tools, "subtask_create"), `{"stage_no":2,"subtasks":[{"title":"跳段","goal":"g","acceptance":["a"]}]}`)
	if !strings.Contains(out, "只能落实") {
		t.Fatalf("跳段应退回: %s", out)
	}
	out = invokeTool(t, toolByName(t, tools, "subtask_create"), `{"stage_no":1,"subtasks":[{"title":"a1","goal":"ga","acceptance":["ac"]}]}`)
	if !strings.Contains(out, "已落实阶段 1") {
		t.Fatalf("落实回执失真: %s", out)
	}
	if fired != 1 {
		t.Fatalf("落实后应触发启动回调 1 次: %d", fired)
	}
	subs, _ := st.StageSubtasks(parent.ID, 1)
	if len(subs) != 1 || subs[0].ConfirmMode != store.ConfirmManual {
		t.Fatalf("阶段 1 子任务失真: %+v", subs)
	}
	// 再落实阶段 1 → 退回（已落实阶段不可改）
	out = invokeTool(t, toolByName(t, tools, "subtask_create"), `{"stage_no":1,"subtasks":[{"title":"再来","goal":"g","acceptance":["a"]}]}`)
	if !strings.Contains(out, "只能落实") {
		t.Fatalf("已落实阶段应不可改: %s", out)
	}

	// deliverable_read：子任务落交付卡后读摘要；无交付卡报错
	if err := st.SetTaskDeliverable(subs[0].ID, map[string]any{"run_id": "r1", "summary": "子任务完成", "artifacts": []map[string]any{{"name": "out.md", "path": "D:/w/out.md"}}, "unfinished": []string{}, "unverified": []string{}}); err != nil {
		t.Fatal(err)
	}
	out = invokeTool(t, toolByName(t, tools, "deliverable_read"), `{"subtask_id":"`+subs[0].ID+`"}`)
	if !strings.Contains(out, "子任务完成") || !strings.Contains(out, "out.md") {
		t.Fatalf("交付读取失真: %s", out)
	}
	out = invokeTool(t, toolByName(t, tools, "deliverable_read"), `{"subtask_id":"nope"}`)
	if !strings.Contains(out, "error") {
		t.Fatalf("不存在的子任务应报错: %s", out)
	}

	// subtask_list：列全子任务（阶段号/状态）
	out = invokeTool(t, toolByName(t, tools, "subtask_list"), `{}`)
	if !strings.Contains(out, `"stage_no":1`) || !strings.Contains(out, "a1") {
		t.Fatalf("清单失真: %s", out)
	}
}
