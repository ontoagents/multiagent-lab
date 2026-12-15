package chat

// REQ-639-9ff3/M447-9ff3 交付卡单测（124 号 §8 T4 清单：结构化/兜底/截断/多块取末）＋
// 观察器端到端：桩模型输出交付块 → task.deliverable 结构化落卡。

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ontoagents/ontoagents/backend/internal/store"
)

func TestDeliverableParse(t *testing.T) {
	long := strings.Repeat("长", 2500)
	// 多块取末＋结构化解析（summary 截断到 2000）
	text := "<deliverable>{\"summary\":\"旧块摘要\"}</deliverable> 中间话 " +
		"<deliverable>{\"summary\":\"" + long + "\",\"artifacts\":[{\"file_id\":\"f1\",\"name\":\"report.md\",\"path\":\"p\"},{\"name\":\"\"},{\"file_id\":\"f1\",\"name\":\"report.md\"}],\"unfinished\":[\"u1\"],\"unverified\":[\"v1\"]}</deliverable>"
	d := BuildDeliverable("r1", text, nil, nil, "")
	if !d.Structured || d.Summary == "" || strings.Contains(d.Summary, "旧块") {
		t.Fatalf("应取末块且结构化: %+v", d)
	}
	if got := len([]rune(d.Summary)); got != 2000 {
		t.Fatalf("summary 应截断到 2000 字: %d", got)
	}
	if len(d.Artifacts) != 1 || d.Artifacts[0].FileID != "f1" {
		t.Fatalf("artifacts 应去空名去重: %+v", d.Artifacts)
	}

	// artifacts 字符串数组（形状漂移）逐项容错：字符串→name
	textStr := "<deliverable>{\"summary\":\"s2\",\"artifacts\":[\"only-name.md\",{\"file_id\":\"f2\",\"name\":\"b.md\"}]}</deliverable>"
	dStr := BuildDeliverable("rs", textStr, nil, nil, "")
	if !dStr.Structured || len(dStr.Artifacts) != 2 || dStr.Artifacts[0].Name != "only-name.md" || dStr.Artifacts[1].FileID != "f2" {
		t.Fatalf("artifacts 字符串形状应容错: %+v", dStr)
	}
	if len(d.Unfinished) != 1 || len(d.Unverified) != 1 {
		t.Fatalf("lists 失真: %+v", d)
	}
	if d.Mark != "" {
		t.Fatalf("无标记应为空: %q", d.Mark)
	}

	// 半截块（无闭合）→ 兜底 structured=false，摘要剥掉残片
	d2 := BuildDeliverable("r2", "正文在前 <deliverable>{\"summary\":\"半", nil, []string{"todo1"}, "verify_failed")
	if d2.Structured || d2.Mark != "verify_failed" {
		t.Fatalf("解析失败应走兜底: %+v", d2)
	}
	if strings.Contains(d2.Summary, "deliverable") || !strings.HasPrefix(d2.Summary, "正文在前") {
		t.Fatalf("兜底摘要应剥残片保留正文: %q", d2.Summary)
	}
	if len(d2.Unfinished) != 1 || d2.Unfinished[0] != "todo1" {
		t.Fatalf("兜底 unfinished 应取 todo 未完成项: %+v", d2)
	}
	if len(d2.Unverified) != 0 {
		t.Fatalf("兜底 unverified 应为空: %+v", d2.Unverified)
	}

	// 列表超 50 项截断；正文超 500 字截断
	many := make([]string, 60)
	for i := range many {
		many[i] = fmt.Sprintf("项%d", i)
	}
	big, _ := json.Marshal(map[string]any{"summary": "s", "unfinished": many})
	longText := strings.Repeat("字", 600) + " <deliverable>" + string(big) + "</deliverable>"
	d3 := BuildDeliverable("r3", longText, []DeliverableArtefct{{FileID: "f", Name: "a"}}, nil, "max_iterations")
	if !d3.Structured || len(d3.Unfinished) != 50 {
		t.Fatalf("列表应截断到 50: %+v", d3)
	}
	if d3.Mark != "max_iterations" || len(d3.Artifacts) != 1 {
		t.Fatalf("标记与事件产物并集失真: %+v", d3)
	}

	// 纯文本无块 → 兜底摘要=正文前 500 字
	d4 := BuildDeliverable("r4", strings.Repeat("文", 600), nil, nil, "")
	if d4.Structured {
		t.Fatalf("无块应兜底: %+v", d4)
	}
	if got := len([]rune(d4.Summary)); got != 500 {
		t.Fatalf("兜底摘要应 500 字: %d", got)
	}

	// 事件产物解析
	ev := ParseArtifactSavedEvents([]string{`{"file_id":"f9","name":"n","path":"p"}`, "not-json", `{"name":""}`})
	if len(ev) != 1 || ev[0].FileID != "f9" {
		t.Fatalf("事件产物解析失真: %+v", ev)
	}

	// todo 未完成项（REQ-668-79d0：cancelled 是合规终态，不计入）
	if got := TodoUnfinishedTitles(`[{"title":"a","status":"done"},{"title":"b","status":"pending"},{"title":"c","status":"in_progress"},{"title":"d","status":"cancelled"}]`); len(got) != 2 || got[0] != "b" || got[1] != "c" {
		t.Fatalf("todo 未完成项应 2（不含 cancelled）: %+v", got)
	}
}

func runTaskAt(t *testing.T, f *taskRunFixture, conv *store.Conversation, ag *store.Agent, runID, input string) *RunResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, err := f.s.Run(ctx, conv, ag, runID, input, 0, false, nil)
	if err != nil {
		t.Fatalf("run %s: %v", runID, err)
	}
	return res
}

// TestTaskRunObserverDeliverable 端到端：桩模型输出交付块 → 运行完成 → task.deliverable
// 结构化落卡（run_id/mark 正确）；打回再跑（无块兜底）→ 卡被最近一次覆盖为 structured=false。
func TestTaskRunObserverDeliverable(t *testing.T) {
	f := newTaskRunFixture(t)
	fake := newFakeChatServer(t)
	var call int
	fake.respond = func(req fakeChatRequest) fakeReply {
		fake.mu.Lock()
		call++
		n := call
		fake.mu.Unlock()
		if n == 1 {
			return fakeReply{content: "已按要求整理。\n<deliverable>{\"summary\":\"交付摘要A\",\"artifacts\":[{\"name\":\"a.md\"}],\"unverified\":[\"未复跑测试\"]}</deliverable>"}
		}
		return fakeReply{content: "改完了，直接看上面。"}
	}
	ag := f.agent(t, fake, "")
	task, conv := f.task(t, ag, store.ConfirmManual, "")
	if res := runTask(t, f.s, conv, ag, "r1"); res.Error != "" {
		t.Fatalf("首轮不应失败: %+v", res)
	}
	got, err := f.st.GetTask(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Deliverable) == 0 {
		t.Fatal("交付卡应已落 task.deliverable")
	}
	var d Deliverable
	if err := json.Unmarshal(got.Deliverable, &d); err != nil {
		t.Fatal(err)
	}
	if !d.Structured || d.Summary != "交付摘要A" || d.RunID != "r1" || len(d.Artifacts) != 1 || len(d.Unverified) != 1 {
		t.Fatalf("交付卡失真: %+v", d)
	}

	// 打回再跑（stub 第二轮无交付块）→ 卡覆盖为兜底（structured=false，mark 空）
	conv2, _ := f.st.GetConversation(conv.ID)
	_ = conv2
	// 打回后重跑＝同一绑定会话发起新运行（api.launchTask 的 reject 同此管线）；Resume 需要挂起态，不适用
	if res := runTaskAt(t, f, conv2, ag, "r2", "打回重写"); res.Error != "" {
		t.Fatalf("重跑不应失败: %+v", res)
	}
	// 经状态机：waiting(deliverable) → run.started → in_progress；本轮无块收束 → waiting(deliverable)
	got, _ = f.st.GetTask(task.ID)
	if got.Status != store.TaskWaiting || got.WaitingKind != store.WaitDeliverable {
		t.Fatalf("打回再跑后应回到待确认交付: %s/%s", got.Status, got.WaitingKind)
	}
	var d2 Deliverable
	if err := json.Unmarshal(got.Deliverable, &d2); err != nil {
		t.Fatal(err)
	}
	if d2.Structured || d2.RunID != "r2" || d2.Summary != "改完了，直接看上面。" {
		t.Fatalf("最近一次卡应覆盖为兜底: %+v", d2)
	}
}
