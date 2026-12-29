// Context 域：跨 run 压缩摘要族——压缩策略解析（REQ-396）、八段式摘要（REQ-201 A3）、
// 持久化游标状态（conversation.context_state）、run 内压缩触发阈值（REQ-631③）。
// REQ-676-ff89/M486-ff89 分域归位：自 context.go/assembler.go 语句逐字搬移，零行为变更。
package chat

import (
	"context"
	"strings"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// contextState 压缩持久化状态（conversation.context_state）。
type contextState struct {
	Summary          string `json:"summary"`
	ThroughMessageID string `json:"through_message_id"`
	CompactedAt      string `json:"compacted_at"`
}

// resolveCompactAgent REQ-396/M192：按 Agent.CompactPolicy 解析摘要执行方——
// ''=本 agent 模型连接（compactor=agent-model）| off=nil（仅剪枝，compactor=off）|
// <连接 id>=以该连接构造摘要 agent（compactor=low-cost:<id>；连接不可解析回落 nil 诚实降级纯裁剪）。
func (s *Service) resolveCompactAgent(ctx context.Context, agent *store.Agent) (*store.Agent, string) {
	if agent == nil {
		return nil, "off"
	}
	switch p := agent.CompactPolicy; {
	case p == "off":
		return nil, "off"
	case p != "":
		cp := *agent
		cp.ModelConnID = &p
		if s.Assembler != nil {
			if _, _, _, err := s.Assembler.buildModel(ctx, &cp); err == nil {
				return &cp, "low-cost:" + p
			}
		}
		return nil, "off" // 指定连接不可解析：诚实降级仅剪枝
	default:
		return agent, "agent-model"
	}
}

// canSummarize 压缩摘要前提：agent 可解析出模型实例（失败降级纯裁剪，不阻断运行）。
func (s *Service) canSummarize(ctx context.Context, agent *store.Agent) bool {
	if s.Assembler == nil || agent == nil {
		return false
	}
	cm, _, _, err := s.Assembler.buildModel(ctx, agent)
	return err == nil && cm != nil
}

// summarizeContext 复用该 agent 的模型对被裁前段生成压缩摘要（固定八段式约束输出，参照 dsh compaction 纪律）。
func (s *Service) summarizeContext(ctx context.Context, agent *store.Agent, dropped []*schema.Message) (string, error) {
	cm, err := s.summarizeModel(ctx, agent)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, m := range dropped {
		switch m.Role {
		case schema.User:
			b.WriteString("[用户] " + m.Content + "\n")
		case schema.Assistant:
			b.WriteString("[助手] " + m.Content + "\n")
			for _, tc := range m.ToolCalls {
				b.WriteString("  [调用工具] " + tc.Function.Name + "(" + tc.Function.Arguments + ")\n")
			}
		case schema.Tool:
			b.WriteString("  [工具结果] " + pruneToolResult(m.Content) + "\n")
		}
	}
	sys := "你是对话历史压缩器。把给定对话前缀压缩为一份供后续轮次参考的摘要，固定输出以下八段 Markdown（无内容写「无」）：## Primary Request and Intent / ## Key Technical Concepts / ## Files and Code / ## Errors and Fixes / ## Pending Jobs / ## Current Work / ## Next Step / ## Critical Context。要求：保留精确的文件路径、命令、错误串、标识符、数值与函数签名；必须记录失败的尝试及原因；不得提及本次压缩行为本身。"
	user := "请压缩以下对话前缀：\n\n" + b.String()
	resp, err := cm.Generate(ctx, []*schema.Message{schema.SystemMessage(sys), schema.UserMessage(user)})
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(resp.Content), nil
}

// summarizeModel 摘要模型获取缝：生产=buildModel（REQ-396 策略连接）；单测注入桩
//（REQ-631-2cea 沿 WrapUpModel 先例）。
func (s *Service) summarizeModel(ctx context.Context, agent *store.Agent) (model.BaseChatModel, error) {
	if s.SummarizeModel != nil {
		return s.SummarizeModel(ctx, agent)
	}
	cm, _, _, err := s.Assembler.buildModel(ctx, agent)
	return cm, err
}

// summarizeTriggerTokens REQ-631-2cea/M439③：run 内压缩触发阈值——standard 档公式同源
// （0=compact/full 或窗口解析失败不挂中间件；full 档 run 内不压缩沿「不限量=存量行为」口径）。
func (a *Assembler) summarizeTriggerTokens(ctx context.Context, ag *store.Agent) int {
	if ag == nil || ag.ContextMode == ContextModeCompact || ag.ContextMode == ContextModeFull {
		return 0
	}
	maxOut := 0
	if ag.MaxTokens != nil && *ag.MaxTokens > 0 {
		maxOut = *ag.MaxTokens
	}
	win, _ := resolveContextWindowFor(a.Store, ag)
	return StandardBudgetTokens(win, maxOut)
}

