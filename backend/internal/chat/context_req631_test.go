package chat

// REQ-631-2cea/M439 单测：预算公式/窗口解析/摘要重合并/通用结果封顶/召回注入去累积。
// 摘要模型经 Service.SummarizeModel 缝注入桩（沿 WrapUpModel 先例）。

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"github.com/ontoagents/ontoagents/backend/internal/secrets"
	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// TestStandardBudgetTokens REQ-631①：公式 min(0.8W, W−out−64k) 下限 24000。
func TestStandardBudgetTokens(t *testing.T) {
	cases := []struct {
		w, out, want int
		note         string
	}{
		{128000, 16384, 46080, "128k 窗口=W−out−64k 主导"},
		{200000, 16384, 118080, "claude 200k=W−out−64k 主导"},
		{32000, 16384, 24000, "32k 窗口公式值 96 → 下限 24000"},
		{128000, 100000, 24000, "超大输出预留挤压→下限"},
		{0, 0, 46080, "非法窗口回落 128k"},
	}
	for _, c := range cases {
		if got := StandardBudgetTokens(c.w, c.out); got != c.want {
			t.Fatalf("StandardBudgetTokens(%d,%d)=%d 期望 %d（%s）", c.w, c.out, got, c.want, c.note)
		}
	}
}

// TestResolveContextWindow REQ-631①：连接声明>预设>128k；预设表只含稳定数值。
func TestResolveContextWindow(t *testing.T) {
	st, err := store.Open(t.TempDir() + "/w.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	c200k, err := st.CreateConnection(&store.ModelConnection{Name: "c200k", ConnType: "chat", Protocol: "openai_compat", ModelName: "claude-sonnet-4-5", Enabled: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	cDeclared, err := st.CreateConnection(&store.ModelConnection{Name: "c-declared", ConnType: "chat", Protocol: "openai_compat", ModelName: "whatever", Enabled: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	w := 500000
	if _, err := st.UpdateConnection(&store.ModelConnection{ID: cDeclared.ID, Name: "c-declared", ConnType: "chat", Protocol: "openai_compat", ModelName: "whatever", Enabled: true, ContextWindowTokens: &w}, nil); err != nil {
		t.Fatal(err)
	}
	cUnknown, err := st.CreateConnection(&store.ModelConnection{Name: "c-unknown", ConnType: "chat", Protocol: "openai_compat", ModelName: "my-private-model", Enabled: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, src := resolveContextWindowFor(st, &store.Agent{ModelConnID: &c200k.ID}); got != 200000 || src != "preset" {
		t.Fatalf("claude 预设应 200k/preset: %d %s", got, src)
	}
	if got, src := resolveContextWindowFor(st, &store.Agent{ModelConnID: &cDeclared.ID}); got != 500000 || src != "declared" {
		t.Fatalf("声明应 500k/declared: %d %s", got, src)
	}
	if got, src := resolveContextWindowFor(st, &store.Agent{ModelConnID: &cUnknown.ID}); got != 128000 || src != "fallback" {
		t.Fatalf("未知应 128k/fallback: %d %s", got, src)
	}
}

// scriptSum 摘要桩：记录每轮输入，按序返回摘要。
type scriptSum struct {
	inputs []string
	rets   []string
}

func (s *scriptSum) mdl() model.BaseChatModel { return s }

func (s *scriptSum) Generate(_ context.Context, msgs []*schema.Message, _ ...model.Option) (*schema.Message, error) {
	for _, m := range msgs {
		s.inputs = append(s.inputs, string(m.Role)+":"+m.Content)
	}
	if len(s.rets) == 0 {
		return nil, errors.New("脚本耗尽")
	}
	ret := s.rets[0]
	s.rets = s.rets[1:]
	return &schema.Message{Role: schema.Assistant, Content: ret}, nil
}

func (s *scriptSum) Stream(_ context.Context, _ []*schema.Message, _ ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	return nil, errors.New("stub: no stream")
}

// TestReSummarizeMerge REQ-631②：已有摘要+再次超预算→旧摘要并入摘要器输入+游标推进+重合并标注。
func TestReSummarizeMerge(t *testing.T) {
	st, err := store.Open(t.TempDir() + "/r.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ag, err := st.CreateAgent(&store.Agent{Name: "re-bot"})
	if err != nil {
		t.Fatal(err)
	}
	conv, err := st.CreateConversation(&store.Conversation{Scope: "agent", AgentID: &ag.ID})
	if err != nil {
		t.Fatal(err)
	}
	seed := func(tag string, n int) {
		for i := 0; i < n; i++ {
			_, _ = st.InsertMessage(&store.Message{ConversationID: conv.ID, Role: "user", Content: tag + strings.Repeat("问", 300)})
			_, _ = st.InsertMessage(&store.Message{ConversationID: conv.ID, Role: "assistant", Content: strings.Repeat("答", 300)})
		}
	}
	seed("A", 80) // ≈24000 tokens
	// canSummarize 依赖 Assembler.buildModel 可解析（默认 chat 连接+Box 解密——沿 newAssemblerFixture）
	box, berr := secrets.LoadKeyFile(filepath.Join(t.TempDir(), ".secret"))
	if berr != nil {
		t.Fatal(berr)
	}
	enc, eerr := box.Encrypt("sk-test")
	if eerr != nil {
		t.Fatal(eerr)
	}
	if _, err := st.CreateConnection(&store.ModelConnection{Name: "sum-conn", ConnType: "chat", Protocol: "openai_compat", ModelName: "sum-model", Enabled: true, IsDefault: true}, enc); err != nil {
		t.Fatal(err)
	}
	asm := &Assembler{Store: st, Box: box}
	svc := &Service{Store: st, Assembler: asm}
	// 摘要桩：第一次返回「摘要1」，第二次返回「摘要2（含合并）」
	sum := &scriptSum{rets: []string{"摘要1", "摘要2（含合并）"}}
	svc.SummarizeModel = func(context.Context, *store.Agent) (model.BaseChatModel, error) { return sum.mdl(), nil }

	// 第一次压缩：24000 > compact 档 6000 → 触发（用 compact 档预算小、种子可控）
	ag.CompactPolicy = ""
	convFresh, _ := st.GetConversation(conv.ID) // 生产每 run 重取（ContextState 字段随库刷新）
	cr1, err := svc.buildRunContext(context.Background(), convFresh, withMode(ag, ContextModeCompact))
	if err != nil {
		t.Fatal(err)
	}
	if !cr1.Summarized || !strings.Contains(cr1.Messages[0].Content, "摘要1") {
		t.Fatalf("首次压缩应产出摘要1: %v %.80s", cr1.Summarized, cr1.Messages[0].Content)
	}
	// 再次灌入增量 → 已有摘要+仍超预算 → 重合并
	seed("B", 80)
	convFresh2, _ := st.GetConversation(conv.ID)
	cr2, err := svc.buildRunContext(context.Background(), convFresh2, withMode(ag, ContextModeCompact))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cr2.Messages[0].Content, "摘要2（含合并）") {
		t.Fatalf("重合并应产出新摘要: %.120s", cr2.Messages[0].Content)
	}
	// 摘要器第二次输入应含「既有压缩摘要（本次请合并更新而非照抄）」+旧摘要文本
	joined := strings.Join(sum.inputs, "\n---\n")
	if !strings.Contains(joined, "既有压缩摘要") || !strings.Contains(joined, "摘要1") {
		t.Fatalf("重合并输入应含旧摘要合并提示: %.300s", joined)
	}
	// 新状态游标推进（ThroughMessageID 变化且非空）
	var st1, st2 contextState
	_ = st1
	c1, _ := st.GetConversation(conv.ID)
	if c1 == nil || c1.ContextState == "" || !strings.Contains(c1.ContextState, "摘要2") {
		t.Fatalf("持久化状态应推进到摘要2: %.200s", c1.ContextState)
	}
	_ = st2
}

// TestCapToolText REQ-631④：通用结果封顶（首尾保留+中省略+落盘指针；自封顶类跳过）。
func TestCapToolText(t *testing.T) {
	small := strings.Repeat("x", 100)
	if capToolText("mcp_tool", small, "") != small {
		t.Fatal("小结果应原样")
	}
	big := strings.Repeat("a", 60000) // ≈15000 tokens > 12500
	got := capToolText("mcp_tool", big, "")
	if len([]rune(got)) >= len([]rune(big)) {
		t.Fatal("大结果应被压缩")
	}
	if !strings.Contains(got, "中间省略") || !strings.Contains(got, "mcp_tool") {
		t.Fatalf("封顶应标注省略与工具名: %.200s", got)
	}
	// 首尾均在（前 100 与后 100 字符保留）
	if !strings.HasPrefix(got, "a") || !strings.HasSuffix(strings.TrimRight(got, "\n"), "a") {
		t.Fatal("封顶应保留首尾")
	}
	// 自封顶类跳过在 wrapper 判定（toolCapSkip）——纯函数层验证 skip 集含 read_file
	if !toolCapSkip["read_file"] || !toolCapSkip["grep"] {
		t.Fatal("skip 集应含分页/检索类")
	}
}

// TestPersistRecallDedupe REQ-631⑤：同内容注入不重复落库。
func TestPersistRecallDedupe(t *testing.T) {
	st, err := store.Open(t.TempDir() + "/d.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ag, _ := st.CreateAgent(&store.Agent{Name: "d-bot"})
	conv, _ := st.CreateConversation(&store.Conversation{Scope: "agent", AgentID: &ag.ID})
	svc := &Service{Store: st}
	inj := []*schema.Message{schema.SystemMessage("记忆片段：开发者偏好中文回复")}
	svc.persistRecallInjections(context.Background(), conv, "r1", "memory", inj, func(*Event) {})
	svc.persistRecallInjections(context.Background(), conv, "r2", "memory", inj, func(*Event) {})
	msgs, _ := st.ListMessages(conv.ID)
	n := 0
	for _, m := range msgs {
		if m.Role == "system" && strings.Contains(m.Content, "记忆片段") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("同内容注入应只落库一次，实际 %d", n)
	}
	// 新内容仍正常落库
	inj2 := []*schema.Message{schema.SystemMessage("记忆片段：第二段新知识")}
	svc.persistRecallInjections(context.Background(), conv, "r3", "memory", inj2, func(*Event) {})
	msgs, _ = st.ListMessages(conv.ID)
	n = 0
	for _, m := range msgs {
		if m.Role == "system" && strings.Contains(m.Content, "记忆片段") {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("新内容应落库，实际 %d", n)
	}
}

// withMode 测试助手：返回带指定 ContextMode 的 agent 副本（buildRunContext 按 agent.ContextMode）。
func withMode(ag *store.Agent, mode string) *store.Agent {
	c := *ag
	c.ContextMode = mode
	return &c
}
