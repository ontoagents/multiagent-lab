package chat

// REQ-660/REQ-637 售后（场景方案 §5.8）：docker 后端的任务上下文透传——dockerTaskContext
// 与进程内装配同源（taskBrief/taskWorkDir）；载荷字段序列化（omitempty：非任务会话不带字段）。

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ontoagents/ontoagents/backend/internal/store"
)

func TestDockerTaskContext_Req660(t *testing.T) {
	st, err := store.Open(t.TempDir() + "/tc.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := &Service{Store: st}

	// 非任务会话：两值皆空（容器行为与存量一致）
	if brief, dir := svc.dockerTaskContext(&store.Conversation{ID: "c1"}); brief != "" || dir != "" {
		t.Fatalf("非任务会话应为空: %q %q", brief, dir)
	}
	// 任务已删（悬挂引用）：为空不报错
	missing := "nope"
	if brief, dir := svc.dockerTaskContext(&store.Conversation{ID: "c1", TaskID: &missing}); brief != "" || dir != "" {
		t.Fatalf("悬挂任务引用应为空: %q %q", brief, dir)
	}

	eng, err := st.CreateEngineering(&store.Engineering{Name: "tc-eng"})
	if err != nil {
		t.Fatal(err)
	}
	agent, err := st.CreateAgent(&store.Agent{Name: "tc-dev"})
	if err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	task, err := st.CreateTask(&store.Task{
		EngineeringID: eng.ID, Title: "实现导出", Description: "按需求实现", Acceptance: []string{"用例通过"},
		WorkDir: repo, AssigneeType: store.AssigneeAgent, AssigneeID: agent.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	taskID := task.ID
	brief, dir := svc.dockerTaskContext(&store.Conversation{ID: "c2", TaskID: &taskID})
	if !strings.Contains(brief, "# 当前任务") || !strings.Contains(brief, "标题：实现导出") || !strings.Contains(brief, "交付要求") {
		t.Fatalf("简报应与进程内同源（标题/交付要求）: %q", brief)
	}
	if dir != repo {
		t.Fatalf("生效目录应=任务目录: %q != %q", dir, repo)
	}

	// 非法（相对）目录 → 目录为空、简报仍在（与进程内 taskWorkDir 同规则回落）
	task2, err := st.CreateTask(&store.Task{
		EngineeringID: eng.ID, Title: "相对目录", WorkDir: "relative/path",
		AssigneeType: store.AssigneeAgent, AssigneeID: agent.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	id2 := task2.ID
	if brief, dir := svc.dockerTaskContext(&store.Conversation{ID: "c3", TaskID: &id2}); brief == "" || dir != "" {
		t.Fatalf("非法目录应回落空目录、简报保留: %q %q", brief, dir)
	}

	// 载荷字段序列化：带值时出现、空值时 omitempty 不带（非任务会话载荷与存量一致）
	b, _ := json.Marshal(agentdRunRequest{TaskBrief: "B", TaskWorkDir: "D"})
	if !strings.Contains(string(b), `"task_brief":"B"`) || !strings.Contains(string(b), `"task_work_dir":"D"`) {
		t.Fatalf("载荷缺任务字段: %s", b)
	}
	b2, _ := json.Marshal(agentdRunRequest{Input: "hi"})
	if strings.Contains(string(b2), "task_brief") || strings.Contains(string(b2), "task_work_dir") {
		t.Fatalf("非任务会话载荷不应带任务字段: %s", b2)
	}
}
