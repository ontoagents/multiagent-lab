// Model 域：模型构建与 ADK 建图——buildModel（连接→BaseChatModel）、modelRetry/Failover（REQ-452）、
// newChatModelAgent（模型+工具+中间件装配为 ChatModelAgent，REQ-454/631）。
// REQ-676-ff89/M486-ff89 分域归位：自 assembler.go 语句逐字搬移，零行为变更。
package chat

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/adk/middlewares/patchtoolcalls"
	"github.com/cloudwego/eino/adk/middlewares/summarization"
	"github.com/cloudwego/eino/components/model"
	einotool "github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"

	"github.com/ontoagents/ontoagents/backend/internal/store"
	"github.com/ontoagents/ontoagents/backend/internal/tool"
)

// newChatModelAgent 构造 ADK ChatModelAgent（统一 ToolsConfig / EmitInternalEvents）。
// REQ-452/M248：全装配点统一挂模型调用重试（幂等白名单+指数退避）与可选故障转移
// （mfc 非 nil 时启用——buildModelFailover 按 agent 备援清单构造）。
// REQ-454/M250：全装配点统一挂 patchtoolcalls 中间件——恢复链路（interrupt resume/崩溃续跑
// checkpoint）消息历史的悬空 ToolCalls 在下次模型调用前自动补合成结果（文案对齐 A1 unknownResultText），
// 防部分 provider 拒收；健康运行零悬空调用零行为变更。
func newChatModelAgent(ctx context.Context, name, description, instruction string, maxIter int, cm model.BaseChatModel, tools []einotool.BaseTool, mfc *adk.ModelFailoverConfig[*schema.Message], summarizeTrigger int) (adk.Agent, error) {
	patch, err := patchtoolcalls.New(ctx, &patchtoolcalls.Config{
		PatchedToolResultGenerator: func(_ context.Context, toolName, toolCallID string, _ *schema.ToolArgument) (*patchtoolcalls.PatchedToolResult, error) {
			return patchedUnknownToolResult(toolName, toolCallID), nil
		},
	})
	if err != nil {
		return nil, fmt.Errorf("create patchtoolcalls middleware: %w", err)
	}
	// REQ-454/M250：patchtoolcalls（悬空调用合成）；REQ-631-2cea/M439③：summarization（run 内
	// 压缩——ContextTokens 触发，0=不挂）。摘要用本模型（REQ-396 低成本连接仅作用于跨 run
	// 持久化层——两层独立，诚实边界）；中间件挂载失败诚实降级（跨 run 压缩仍由 buildRunContext 承载）。
	handlers := []adk.ChatModelAgentMiddleware{patch}
	if summarizeTrigger > 0 {
		if sum, serr := summarization.New(ctx, &summarization.Config{
			Model:   cm,
			Trigger: &summarization.TriggerCondition{ContextTokens: summarizeTrigger},
		}); serr == nil {
			handlers = append(handlers, sum)
		} else {
			_ = fmt.Errorf("summarization middleware unavailable: %v", serr)
		}
	}
	inst, err := adk.NewChatModelAgent(ctx, &adk.ChatModelAgentConfig{
		Name:          name,
		Description:   description,
		Instruction:   instruction, // M9：ComposeInstruction 技能注入后文本
		Model:         cm,
		MaxIterations: normalizeMaxIter(maxIter),
		ToolsConfig: adk.ToolsConfig{
			ToolsNodeConfig: compose.ToolsNodeConfig{
				Tools: tools,
				// REQ-628-3f9a/M436①：未知工具名回执回喂（幻觉工具名不再整 run 失败）
				UnknownToolsHandler: unknownToolHandler(ctx, tools),
			},
			// agent_as_tool / transfer 模式下内层 Agent 事件流出（subagent 事件时间线，M4）
			EmitInternalEvents: true,
		},
		ModelRetryConfig:    modelRetryConfig(),
		ModelFailoverConfig: mfc,
		Handlers:            handlers,
	})
	if err != nil {
		return nil, fmt.Errorf("create adk agent %q: %w", name, err)
	}
	return inst, nil
}

// patchedUnknownToolResult REQ-454/M250：悬空 ToolCalls 的合成结果——文案对齐 A1
// unknownResultText（结果未知+重试边界纪律），附 patchtoolcalls 溯源尾注。
func patchedUnknownToolResult(toolName, toolCallID string) *patchtoolcalls.PatchedToolResult {
	return &patchtoolcalls.PatchedToolResult{Content: unknownResultText + "（patchtoolcalls 合成，tool=" + toolName + " id=" + toolCallID + "）"}
}

// modelRetryMax 模型调用重试次数（REQ-452/M248；环境变量 MODEL_RETRY_MAX 可调，默认 2，0=关闭）。
func modelRetryMax() int {
	if v := os.Getenv("MODEL_RETRY_MAX"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 && n <= 10 {
			return n
		}
	}
	return 2
}

// modelRetryConfig 模型调用重试配置（REQ-452/M248）：幂等可重试白名单（复用 REQ-202④
// IsIdempotentRetryable，补 429/rate limit）+ 指数退避（eino 默认 100ms 起步上限 10s 带抖动）。
// 诚实边界：流式已产出增量（部分内容可能已下发客户端）不重试——防重复输出；
// 主动停止（ctx 取消）不重试。流正常结束（Err==nil）不重试原样接受。
func modelRetryConfig() *adk.ModelRetryConfig {
	return &adk.ModelRetryConfig{
		MaxRetries: modelRetryMax(),
		ShouldRetry: func(ctx context.Context, rc *adk.RetryContext) *adk.RetryDecision {
			if rc == nil || rc.Err == nil || ctx.Err() != nil {
				return nil
			}
			if !IsIdempotentRetryable(rc.Err) {
				return nil
			}
			if messageHasEmittedContent(rc.OutputMessage) {
				return nil
			}
			return &adk.RetryDecision{Retry: true}
		},
	}
}

// messageHasEmittedContent 判定消息是否已产出可见内容（REQ-452/M248 防重复输出边界）——
// 流式重试/故障转移都会重放请求，已有增量下发的调用不再重放。
func messageHasEmittedContent(m *schema.Message) bool {
	if m == nil {
		return false
	}
	return m.Content != "" || m.ReasoningContent != "" || len(m.ToolCalls) > 0 || len(m.MultiContent) > 0
}

// buildModelFailover agent 级备援模型连接故障转移配置（REQ-452/M248）。
// 主连接持续失败（重试耗尽仍失败）时按备援清单顺序切换（eino 内部先试最近成功连接）；
// 空清单返回 nil（存量零回归）。切换即 run.warning 诚实标注（经 ctx 事件汇，SSE+落库同源）。
// 诚实边界：流式已产出增量不切换（防重复输出）；主动停止不切换；备援连接停用/不可达
// 即终止故障转移并如实报错（不静默跳过——装配期不预解析，失败面收敛在真实切换时点）。
func (a *Assembler) buildModelFailover(ctx context.Context, ag *store.Agent) *adk.ModelFailoverConfig[*schema.Message] {
	if a.Store == nil || len(ag.ModelFailoverConnIDs) == 0 {
		return nil
	}
	ids := ag.ModelFailoverConnIDs
	return &adk.ModelFailoverConfig[*schema.Message]{
		MaxRetries: uint(len(ids)),
		ShouldFailover: func(ctx context.Context, outputMessage *schema.Message, outputErr error) bool {
			if outputErr == nil || ctx.Err() != nil || errors.Is(outputErr, context.Canceled) {
				return false
			}
			return !messageHasEmittedContent(outputMessage)
		},
		GetFailoverModel: func(ctx context.Context, fc *adk.FailoverContext[*schema.Message]) (model.BaseChatModel, []*schema.Message, error) {
			idx := int(fc.FailoverAttempt) - 1
			if idx < 0 || idx >= len(ids) {
				return nil, nil, fmt.Errorf("备援模型连接已用尽（共 %d 个）", len(ids))
			}
			rec, err := a.Store.GetConnectionRecord(ids[idx])
			if err != nil {
				return nil, nil, fmt.Errorf("解析备援模型连接 %s: %w", ids[idx], err)
			}
			if !rec.Conn.Enabled {
				return nil, nil, fmt.Errorf("备援模型连接 %q 已停用，请在「设置-模型管理」启用或更换", rec.Conn.Name)
			}
			apiKey := ""
			if a.Box != nil && len(rec.Encrypted) > 0 {
				if apiKey, err = a.Box.Decrypt(rec.Encrypted); err != nil {
					return nil, nil, fmt.Errorf("decrypt api key: %w", err)
				}
			}
			bcm, err := buildChatModel(ctx, rec.Conn, apiKey, ag.Temperature, ag.MaxTokens)
			if err != nil {
				return nil, nil, err
			}
			// REQ-117：备援连接同走观测包装（level>0 时采集 model.step，身份一致）
			bcm = wrapDebug(bcm, ag.Name, debugFrom(ctx))
			tool.EmitEvent(ctx, "run.warning", map[string]any{
				"message": fmt.Sprintf("模型连接持续失败（%v），已切换备援连接 %s@%s（第 %d/%d 备援）",
					fc.LastErr, rec.Conn.Name, rec.Conn.ModelName, fc.FailoverAttempt, len(ids)),
			})
			return bcm, nil, nil
		},
	}
}

// buildModel 解析模型连接（Agent 显式指定 > 全局默认 chat 连接）并构造 ChatModel。
func (a *Assembler) buildModel(ctx context.Context, ag *store.Agent) (model.BaseChatModel, string, string, error) {
	var rec *store.ConnectionRecord
	var err error
	if ag.ModelConnID != nil && *ag.ModelConnID != "" {
		rec, err = a.Store.GetConnectionRecord(*ag.ModelConnID)
		if err != nil {
			return nil, "", "", fmt.Errorf("resolve model connection %s: %w", *ag.ModelConnID, err)
		}
	} else {
		def, derr := a.Store.GetDefaultConnection("chat")
		if derr != nil {
			return nil, "", "", derr
		}
		if def == nil {
			return nil, "", "", &ModelNotConfiguredError{}
		}
		rec, err = a.Store.GetConnectionRecord(def.ID)
		if err != nil {
			return nil, "", "", err
		}
	}
	if !rec.Conn.Enabled {
		return nil, "", "", fmt.Errorf("模型连接 %q 已停用，请在「设置-模型连接」启用或更换", rec.Conn.Name)
	}

	apiKey := ""
	if len(rec.Encrypted) > 0 {
		apiKey, err = a.Box.Decrypt(rec.Encrypted)
		if err != nil {
			return nil, "", "", fmt.Errorf("decrypt api key: %w", err)
		}
	}

	// REQ-172：按连接协议构造（openai_compat → OpenAI 兼容通道；anthropic → Messages API 通道）
	cm, err := buildChatModel(ctx, rec.Conn, apiKey, ag.Temperature, ag.MaxTokens)
	if err != nil {
		return nil, "", "", err
	}
	// REQ-117/M17：按观测级别包装（level 0 原样返回），每次 Generate/Stream 采集 model.step
	cm = wrapDebug(cm, ag.Name, debugFrom(ctx))
	return cm, rec.Conn.Name + "@" + rec.Conn.ModelName, rec.Conn.ID, nil
}

// ModelNotConfiguredError 未配置可用 chat 模型连接。
type ModelNotConfiguredError struct{}

func (e *ModelNotConfiguredError) Error() string {
	return "未配置可用的对话模型连接，请先到「设置-模型连接」添加并启用（可设为默认）"
}
