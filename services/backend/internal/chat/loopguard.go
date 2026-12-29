// REQ-628-3f9a/M436②：迭代上限优雅收尾。
// 现状（123 号 §1.1）：eino ADK 在模型反复要求调工具耗尽 MaxIterations 时抛
// ErrExceedMaxIterations（adk/react.go 迭代前置校验），runFinalize 落 run.error code=run_failed——
// 「干了很多步却在最后一步报错」，已完成产物不可见结论。本件把它转为一次**无工具收尾调用**：
// 以本次 run 已累积的消息（含工具轨迹，mergeToolTurns 保全）+收尾指令直接 Generate，
// 产出阶段结论正常落库；run.finished reason=max_iterations（新终态）。收尾调用自身失败回落
// run.error（不吞错）。用户随后发送「继续」沿既有历史续跑（工具轨迹已在库，零新机制）。
// 边界：收尾路径不走 verify_on_stop 背压与不变量检查（degraded completion，非 completed 语义）；
// max_iteration 默认值 25 不动；不改 eino 源码。
package chat

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// maxIterWrapPrompt 收尾指令（以 user 角色追加——收尾不是新任务，是同一任务的截断汇报）。
const maxIterWrapPrompt = "（系统提示）你已达到本次运行的最大迭代步数上限，本轮不能再调用任何工具。" +
	"请基于以上对话与工具结果立即收尾：1) 直接结论或阶段成果；2) 已完成事项清单；" +
	"3) 未完成事项与下一步建议。不要再尝试调用工具。"

// maxIterWrapTimeout 收尾调用的独立上限（主循环已达上限，收尾不兜圈子）。
const maxIterWrapTimeout = 90 * time.Second

// wrapUpAfterMaxIter 发起一次无工具收尾调用并把产出落库+发终态事件。
// 返回 false=收尾失败（调用方回落 run.error 原语义）。
func (s *Service) wrapUpAfterMaxIter(ctx context.Context, rc *runConsumer, conv *store.Conversation, agent *store.Agent, runID string, emit EmitFn, finishData func(string) map[string]any) bool {
	genCtx, cancel := context.WithTimeout(ctx, maxIterWrapTimeout)
	defer cancel()
	cm, err := s.wrapUpModel(genCtx, agent)
	if err != nil {
		log.Printf("[chat] max-iter wrap-up build model: %v", err)
		return false
	}
	cr, err := s.buildRunContext(genCtx, conv, agent)
	if err != nil {
		log.Printf("[chat] max-iter wrap-up rebuild history: %v", err)
		return false
	}
	msgs := append(cr.Messages, schema.UserMessage(maxIterWrapPrompt))
	out, err := cm.Generate(genCtx, msgs)
	if err != nil {
		log.Printf("[chat] max-iter wrap-up generate: %v", err)
		return false
	}
	if out == nil || strings.TrimSpace(out.Content) == "" {
		return false
	}
	// 产出即流式呈现（与常规正文同一消费面），并独立落一条 assistant 消息
	//（此前部分产物已由 runFinalize 头部 rc.buf 落库，收尾文本不混入——阶段结论可溯源）。
	s.emitAndRecord(ctx, conv, runID, newEvent("message.delta", runID, map[string]any{"delta": out.Content}), emit)
	if _, err := s.Store.InsertMessage(&store.Message{ConversationID: conv.ID, Role: "assistant", Content: out.Content}); err != nil {
		log.Printf("[chat] max-iter wrap-up save assistant: %v", err)
	}
	limit := 0
	if rc != nil && rc.rt != nil {
		limit = rc.rt.MaxIteration
	}
	s.emitAndRecord(ctx, conv, runID, newEvent("run.warning", runID, map[string]any{
		"message": fmt.Sprintf("已达到最大迭代次数上限（%d）——已发起一次无工具收尾调用给出阶段结论；发送「继续」可沿既有上下文续跑", limit),
		"max_iterations_reached": map[string]any{"limit": limit},
	}), emit)
	s.emitAndRecord(ctx, conv, runID, newEvent("run.finished", runID, finishData("max_iterations")), emit)
	return true
}

// wrapUpModel 收尾模型获取缝：生产=buildModel（同连接同参）；单测注入桩（沿 assembleOverride/SetRunJudge 先例）。
func (s *Service) wrapUpModel(ctx context.Context, agent *store.Agent) (model.BaseChatModel, error) {
	if s.WrapUpModel != nil {
		return s.WrapUpModel(ctx, agent)
	}
	cm, _, _, err := s.Assembler.buildModel(ctx, agent)
	return cm, err
}
