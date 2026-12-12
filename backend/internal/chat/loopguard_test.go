package chat

// REQ-628-3f9a/M436：循环容错单测——
//   - TestUnknownToolReceipt：模型幻觉工具名 → UnknownToolsHandler 结构化回执回喂 + run.warning
//     → 模型据回执改答 → run 正常 completed（不再整 run 失败）；
//   - TestMaxIterWrapUp：模型反复调工具耗尽 MaxIterations → 一次无工具收尾调用给出阶段结论
//     → run.finished reason=max_iterations + assistant 落库 + run.warning；
//   - TestMaxIterWrapUpFallback：收尾调用自身失败 → 回落 run.error（不吞错）。
// 桩模型直驱（沿 turnloop_test.go stub 形态；Service 手工装配 + WrapUpModel 缝注入）。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudwego/eino/components/model"
	einotool "github.com/cloudwego/eino/components/tool"
	toolutils "github.com/cloudwego/eino/components/tool/utils"
	"github.com/cloudwego/eino/schema"

	"github.com/ontoagents/ontoagents/backend/internal/store"
	"github.com/ontoagents/ontoagents/backend/internal/tool"
)

// lgTimeTool 真实可执行的小工具（收尾测试用——模型反复调它耗尽迭代）。
func lgTimeTool(t *testing.T) einotool.BaseTool {
	t.Helper()
	tp, err := toolutils.InferTool("lg_time", "返回固定时间（循环容错测试）",
		func(_ context.Context, _ struct{}) (string, error) {
			return "2026-12-01T00:00:00Z", nil
		})
	if err != nil {
		t.Fatal(err)
	}
	return tp
}

// lgToolCallModel 桩模型：始终返回对指定工具的调用（耗尽迭代用）。
type lgToolCallModel struct{ tool string }

func (m lgToolCallModel) Generate(_ context.Context, _ []*schema.Message, _ ...model.Option) (*schema.Message, error) {
	return &schema.Message{Role: schema.Assistant, ToolCalls: []schema.ToolCall{{
		ID: "call-1", Function: schema.FunctionCall{Name: m.tool, Arguments: "{}"},
	}}}, nil
}

func (m lgToolCallModel) Stream(_ context.Context, _ []*schema.Message, _ ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	return nil, errors.New("stub: streaming not supported")
}

// lgScriptModel 脚本桩：按调用次序返回脚本项（tool_call 或文本）；记录每轮输入。
type lgScriptModel struct {
	script [](*schema.Message) // 依次返回
	inputs [][]*schema.Message
	calls  atomic.Int32
}

func (m *lgScriptModel) Generate(_ context.Context, msgs []*schema.Message, _ ...model.Option) (*schema.Message, error) {
	m.inputs = append(m.inputs, msgs)
	i := int(m.calls.Add(1)) - 1
	if i >= len(m.script) {
		return &schema.Message{Role: schema.Assistant, Content: fmt.Sprintf("脚本耗尽（第 %d 次调用）", i+1)}, nil
	}
	return m.script[i], nil
}

func (m *lgScriptModel) Stream(_ context.Context, _ []*schema.Message, _ ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	return nil, errors.New("stub: streaming not supported")
}

// lgEvsMu 事件收集器的追加锁：emit 会从消费协程与工具协程（UnknownToolsHandler 经 ctx 汇流）两路并发
// 到达——不加锁在 -race 下报数据竞争（2026-12-12 回归时补，测试内竞态、产品代码无涉）。
var lgEvsMu sync.Mutex

// lgCollect emit 收集器（终态与 warning 断言用）。
func lgCollect() (func(*Event), *[]Event) {
	var evs []Event
	return func(e *Event) {
		lgEvsMu.Lock()
		evs = append(evs, *e)
		lgEvsMu.Unlock()
	}, &evs
}

// evData 反序列化事件载荷（chat.Event.Data 为 json.RawMessage）。
func evData(t *testing.T, ev Event) map[string]any {
	t.Helper()
	var m map[string]any
	if len(ev.Data) > 0 {
		if err := json.Unmarshal(ev.Data, &m); err != nil {
			t.Fatalf("事件载荷非法 JSON: %v", err)
		}
	}
	return m
}

// lgRunCtx 运行 ctx：挂 EventSink（生产由 runOnce 注入；直测沿同语义——UnknownToolsHandler
// 等装配层/工具层事件经 ctx 汇流出，无汇静默跳过）。
func lgRunCtx(evs *[]Event) context.Context {
	return tool.WithEventSink(context.Background(), func(typ string, data map[string]any) {
		b, _ := json.Marshal(data)
		lgEvsMu.Lock()
		*evs = append(*evs, Event{Type: typ, Data: b})
		lgEvsMu.Unlock()
	})
}

// lgRun 组装+运行+收尾（runOnce 装配链之外的直测形态——沿 turnloop_test）。
func lgRun(t *testing.T, s *Service, conv *store.Conversation, ag *store.Agent, agentInst interface {
	Run(ctx context.Context, input []*schema.Message, opts ...interface{}) (*schema.Message, error)
}) {
	t.Helper()
}

// TestUnknownToolReceipt 幻觉工具名回执回喂（REQ-628①）。
func TestUnknownToolReceipt(t *testing.T) {
	s := tlService(t)
	conv, ag := tlConv(t, s)
	// 脚本：第 1 轮幻觉调用 no_such_tool；第 2 轮（见到回执后）改用 lg_time；第 3 轮直答
	script := &lgScriptModel{script: []*schema.Message{
		{Role: schema.Assistant, ToolCalls: []schema.ToolCall{{
			ID: "c1", Function: schema.FunctionCall{Name: "no_such_tool", Arguments: "{}"},
		}}},
		{Role: schema.Assistant, ToolCalls: []schema.ToolCall{{
			ID: "c2", Function: schema.FunctionCall{Name: "lg_time", Arguments: "{}"},
		}}},
		{Role: schema.Assistant, Content: "已确认时间，任务完成"},
	}}
	inst, err := newChatModelAgent(context.Background(), "lg-root", "", "", 8, script, []einotool.BaseTool{lgTimeTool(t)}, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	rt := &BuildResult{Agent: inst, AgentName: "lg-root", MaxIteration: 8}
	emit, evs := lgCollect()
	runCtx := lgRunCtx(evs)
	rc := newRunConsumer(s, runCtx, conv, "lg_unknown", rt, emit, time.Now(), false, nil)
	if _, err := s.Store.InsertMessage(&store.Message{ConversationID: conv.ID, Role: "user", Content: "现在几点"}); err != nil {
		t.Fatal(err)
	}
	s.runTurnLoop(runCtx, rc, conv, ag, rt, "lg_unknown", checkPointIDOf("lg_unknown"),
		[]*schema.Message{schema.UserMessage("现在几点")}, nil, &obsHandler{}, true)
	if res := s.runFinalize(runCtx, rc, conv, ag, "lg_unknown", time.Now(), emit, &RunResult{}, finalizeOpts{}); res.Error != "" {
		t.Fatalf("幻觉工具名不应终止 run，实得 res.Error=%q", res.Error)
	}
	// 回执被回喂：第 2 轮模型输入的 tool 消息应含 unknown_tool 结构化回执
	if len(script.inputs) < 2 {
		t.Fatalf("模型应至少被调用 2 次，实际 %d", len(script.inputs))
	}
	sawReceipt := false
	for _, m := range script.inputs[1] {
		if m.Role == schema.Tool && strings.Contains(m.Content, "unknown_tool") && strings.Contains(m.Content, "lg_time") {
			sawReceipt = true
		}
	}
	if !sawReceipt {
		t.Fatalf("第 2 轮输入应含 unknown_tool 回执（附可用工具清单）")
	}
	// run.warning 留痕
	warned := false
	for _, ev := range *evs {
		if ev.Type == "run.warning" && strings.Contains(fmt.Sprint(evData(t, ev)["message"]), "不存在的工具") {
			warned = true
		}
	}
	if !warned {
		t.Fatalf("应发 run.warning 留痕幻觉工具名")
	}
	// 终态 completed（runFinalize default 分支）
	finished := false
	for _, ev := range *evs {
		if ev.Type == "run.finished" && evData(t, ev)["reason"] == "completed" {
			finished = true
		}
	}
	if !finished {
		t.Fatalf("run 应正常 completed")
	}
}

// TestMaxIterWrapUp 迭代上限收尾（REQ-628②）：耗尽上限→收尾调用→reason=max_iterations。
func TestMaxIterWrapUp(t *testing.T) {
	s := tlService(t)
	conv, ag := tlConv(t, s)
	// 主模型：永远要求调工具（耗尽 MaxIterations=1）
	main := lgToolCallModel{tool: "lg_time"}
	inst, err := newChatModelAgent(context.Background(), "lg-root", "", "", 1, main, []einotool.BaseTool{lgTimeTool(t)}, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	// 收尾桩：返回阶段结论
	wrapUp := &lgScriptModel{script: []*schema.Message{
		{Role: schema.Assistant, Content: "阶段结论：已查询到时间；未完成：整点报时任务"},
	}}
	s.WrapUpModel = func(context.Context, *store.Agent) (model.BaseChatModel, error) { return wrapUp, nil }
	rt := &BuildResult{Agent: inst, AgentName: "lg-root", MaxIteration: 1}
	emit, evs := lgCollect()
	runCtx := lgRunCtx(evs)
	rc := newRunConsumer(s, runCtx, conv, "lg_wrap", rt, emit, time.Now(), false, nil)
	if _, err := s.Store.InsertMessage(&store.Message{ConversationID: conv.ID, Role: "user", Content: "长任务"}); err != nil {
		t.Fatal(err)
	}
	s.runTurnLoop(runCtx, rc, conv, ag, rt, "lg_wrap", checkPointIDOf("lg_wrap"),
		[]*schema.Message{schema.UserMessage("长任务")}, nil, &obsHandler{}, true)
	res := s.runFinalize(runCtx, rc, conv, ag, "lg_wrap", time.Now(), emit, &RunResult{}, finalizeOpts{})
	if res.Error != "" {
		t.Fatalf("收尾成功后不应报错：%q", res.Error)
	}
	// 终态 reason=max_iterations
	finished := false
	for _, ev := range *evs {
		if ev.Type == "run.finished" && evData(t, ev)["reason"] == "max_iterations" {
			finished = true
		}
	}
	if !finished {
		t.Fatalf("终态应为 run.finished reason=max_iterations，事件=%v", *evs)
	}
	// 收尾文本落库 + 收尾模型收到收尾指令
	msgs, _ := s.Store.ListMessages(conv.ID)
	sawWrap := false
	for _, m := range msgs {
		if m.Role == "assistant" && strings.Contains(m.Content, "阶段结论") {
			sawWrap = true
		}
	}
	if !sawWrap {
		t.Fatalf("收尾文本应作为 assistant 消息落库")
	}
	if len(wrapUp.inputs) != 1 {
		t.Fatalf("收尾模型应被调用 1 次，实际 %d", len(wrapUp.inputs))
	}
	last := wrapUp.inputs[0][len(wrapUp.inputs[0])-1]
	if !strings.Contains(last.Content, "最大迭代步数上限") {
		t.Fatalf("收尾输入末条应为收尾指令，实得 %q", last.Content)
	}
	// run.warning 说明上限
	warned := false
	for _, ev := range *evs {
		if ev.Type == "run.warning" && strings.Contains(fmt.Sprint(evData(t, ev)["message"]), "最大迭代次数上限") {
			warned = true
		}
	}
	if !warned {
		t.Fatalf("应发 run.warning 说明已达上限")
	}
}

// TestMaxIterWrapUpFallback 收尾调用失败回落 run.error（REQ-628② 不吞错）。
func TestMaxIterWrapUpFallback(t *testing.T) {
	s := tlService(t)
	conv, ag := tlConv(t, s)
	main := lgToolCallModel{tool: "lg_time"}
	inst, err := newChatModelAgent(context.Background(), "lg-root", "", "", 1, main, []einotool.BaseTool{lgTimeTool(t)}, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	s.WrapUpModel = func(context.Context, *store.Agent) (model.BaseChatModel, error) {
		return nil, errors.New("wrap-up stub failure")
	}
	rt := &BuildResult{Agent: inst, AgentName: "lg-root", MaxIteration: 1}
	emit, evs := lgCollect()
	runCtx := lgRunCtx(evs)
	rc := newRunConsumer(s, runCtx, conv, "lg_wrapfail", rt, emit, time.Now(), false, nil)
	if _, err := s.Store.InsertMessage(&store.Message{ConversationID: conv.ID, Role: "user", Content: "长任务"}); err != nil {
		t.Fatal(err)
	}
	s.runTurnLoop(runCtx, rc, conv, ag, rt, "lg_wrapfail", checkPointIDOf("lg_wrapfail"),
		[]*schema.Message{schema.UserMessage("长任务")}, nil, &obsHandler{}, true)
	res := s.runFinalize(runCtx, rc, conv, ag, "lg_wrapfail", time.Now(), emit, &RunResult{}, finalizeOpts{})
	if res.Error == "" || !strings.Contains(res.Error, "收尾调用失败") {
		t.Fatalf("收尾失败应回落 run.error（含「收尾调用失败」），实得 %q", res.Error)
	}
	errored := false
	for _, ev := range *evs {
		if ev.Type == "run.error" {
			errored = true
		}
	}
	if !errored {
		t.Fatalf("应发 run.error 事件")
	}
}
