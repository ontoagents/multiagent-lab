// REQ-627-2881/M435：外部推理后端工具事件字段规范化（单点）。
//
// 外部三适配器（acp/sdk/cli）历史发射形态为 name / args(对象) | args_raw(串)，而进程内路径
// （runner.go emitToolCall / tool.result 分支）与全部消费面（web ToolPhase/runApply、
// agenteval trace.go）读的都是规范键。本函数是外部事件进入平台事件面（SSE+run_event 落库）
// 前的唯一规范化点（123 号 §4.1①「单点，只许一处」）：
//
//	tool.call   = tool_name / arguments（原始 JSON 串）/ tool_call_id（有则带）/ source（有则带）
//	tool.result = tool_name / content / tool_call_id（有则带）/ error / source
//
// 不保留 name/args 兼容别名——123 号 §4.1「过渡期可保留」为可选项，实测无任何消费方读旧键
// （前端读 tool_name/arguments，评测器读 tool_name），卸载即净、不留双schema。
package chat

import (
	"encoding/json"
	"strings"
)

// NormalizeExternalToolEvent 把外部适配器事件的旧键映射为规范键（纯函数，不改入参 map）。
// 非 tool.call/tool.result 事件原样返回。
func NormalizeExternalToolEvent(typ string, data map[string]any) map[string]any {
	if data == nil || (typ != "tool.call" && typ != "tool.result") {
		return data
	}
	out := make(map[string]any, len(data)+2)
	for k, v := range data {
		out[k] = v
	}
	// ① 工具名：name → tool_name（ACP 通道取自 session/update 的 title——dsh 实现里 title 即
	// 工具名〔packages/acp/acp/src/updates.ts:56 title: event.data.name〕，非展示标题）。
	if s, ok := out["name"].(string); ok && s != "" {
		if _, exists := out["tool_name"]; !exists {
			out["tool_name"] = s
		}
		delete(out, "name")
	}
	if typ == "tool.call" {
		// ② 入参：args(对象) / args_raw(串) / arguments(串) 三形态归一为 arguments 原始 JSON 串
		//（与进程内 tc.Function.Arguments 同形——string）。
		if _, exists := out["arguments"]; !exists {
			switch v := out["args"].(type) {
			case string:
				if strings.TrimSpace(v) != "" {
					out["arguments"] = v
				}
			case map[string]any:
				if b, err := json.Marshal(v); err == nil && len(v) > 0 {
					out["arguments"] = string(b)
				}
			}
		}
		if _, exists := out["arguments"]; !exists {
			if raw, ok := out["args_raw"].(string); ok && strings.TrimSpace(raw) != "" {
				out["arguments"] = raw
			}
		}
		delete(out, "args")
		delete(out, "args_raw")
	}
	return out
}
