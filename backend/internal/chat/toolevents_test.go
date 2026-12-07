package chat

import (
	"encoding/json"
	"reflect"
	"testing"
)

// REQ-627-2881/M435：外部工具事件字段规范化单测——三适配器历史形态 + 规范形直通 + 结果事件。
func TestNormalizeExternalToolEvent(t *testing.T) {
	cases := []struct {
		name string
		typ  string
		in   map[string]any
		want map[string]any
	}{
		{
			name: "ACP 形态：name+args 对象+tool_call_id",
			typ:  "tool.call",
			in:   map[string]any{"name": "read_file", "source": "inference", "args": map[string]any{"path": "a.txt"}, "tool_call_id": "call-1"},
			want: map[string]any{"tool_name": "read_file", "source": "inference", "arguments": `{"path":"a.txt"}`, "tool_call_id": "call-1"},
		},
		{
			name: "SDK 形态：name+args_raw 串",
			typ:  "tool.call",
			in:   map[string]any{"name": "grep", "source": "inference", "args_raw": `{"pattern":"x"}`},
			want: map[string]any{"tool_name": "grep", "source": "inference", "arguments": `{"pattern":"x"}`},
		},
		{
			name: "CLI 形态：name+args，无 id",
			typ:  "tool.call",
			in:   map[string]any{"name": "write_file", "source": "inference", "args": map[string]any{"path": "b.txt", "content": "hi"}},
			want: map[string]any{"tool_name": "write_file", "source": "inference", "arguments": `{"content":"hi","path":"b.txt"}`},
		},
		{
			name: "已规范形直通（进程内同形，不重复处理）",
			typ:  "tool.call",
			in:   map[string]any{"tool_name": "todo_write", "arguments": `{"items":[]}`, "tool_call_id": "c2"},
			want: map[string]any{"tool_name": "todo_write", "arguments": `{"items":[]}`, "tool_call_id": "c2"},
		},
		{
			name: "tool.result：name→tool_name，content/error 保留",
			typ:  "tool.result",
			in:   map[string]any{"name": "read_file", "source": "inference", "content": "...", "error": true, "tool_call_id": "call-1"},
			want: map[string]any{"tool_name": "read_file", "source": "inference", "content": "...", "error": true, "tool_call_id": "call-1"},
		},
		{
			name: "空 args 对象不产生 arguments 键",
			typ:  "tool.call",
			in:   map[string]any{"name": "glob", "args": map[string]any{}},
			want: map[string]any{"tool_name": "glob"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := NormalizeExternalToolEvent(c.typ, c.in)
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("规范化结果不符：\n got=%#v\nwant=%#v", got, c.want)
			}
			// 入参 map 不被改写（纯函数）
		})
	}
	// 非 tool 事件与 nil 原样返回
	if got := NormalizeExternalToolEvent("message.delta", map[string]any{"delta": "x"}); got["delta"] != "x" {
		t.Fatalf("message.delta 不应被改写: %#v", got)
	}
	if got := NormalizeExternalToolEvent("tool.call", nil); got != nil {
		t.Fatalf("nil 应原样返回: %#v", got)
	}
}

// arguments 归一产物必须是合法 JSON 串（与进程内 tc.Function.Arguments 同形，可被消费方 parse）。
func TestNormalizeExternalToolEventArgumentsJSON(t *testing.T) {
	got := NormalizeExternalToolEvent("tool.call", map[string]any{
		"name": "read_file", "args": map[string]any{"path": "x.md", "offset": float64(10)},
	})
	raw, ok := got["arguments"].(string)
	if !ok {
		t.Fatalf("arguments 应为 string: %#v", got["arguments"])
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatalf("arguments 应为合法 JSON: %v（raw=%s）", err, raw)
	}
	if m["path"] != "x.md" || m["offset"] != float64(10) {
		t.Fatalf("arguments 内容不符: %#v", m)
	}
}
