package chat

// REQ-668-79d0/M478-79d0：任务清单回注。清单此前只存在于历史里的 todo_write 回执（工具结果
// 随 A2 裁剪/A3 压缩可能离开模型视野）——每次组装上下文（新运行、steer 轮重建、取消暂停）按
// 归属在尾部补一份快照（System 消息，沿召回注入先例）：
//   - 续跑语义（取消暂停/定时续跑/协调者回喂/steer 轮）或清单为本次运行所写：当前清单全文——
//     续跑「按清单推进」的可靠依据；
//   - 新用户轮且清单属于更早的运行：只列未收尾事项（有上限）——仅供参考，是否继续由用户本轮
//     指令决定；上一轮清单已全部收尾则不回注。
// 不落库（conversation.todo_json＋状态留痕可重建）；挂起恢复（Resume）从 checkpoint 续跑不经此路。

import (
	"context"
	"fmt"
	"strings"

	"github.com/ontoagents/ontoagents/backend/internal/store"
	"github.com/ontoagents/ontoagents/backend/internal/tool"
)

const (
	todoNoteOpenCap  = 10  // 新用户轮回注的未收尾项上限
	todoNoteTitleCap = 120 // 回注单项标题 rune 上限
)

func (s *Service) todoContextNote(ctx context.Context, conv *store.Conversation) string {
	tri, ok := tool.TodoRunFromContext(ctx)
	if !ok || conv == nil || s.Store == nil {
		return ""
	}
	cur, err := s.Store.GetConversation(conv.ID)
	if err != nil {
		return ""
	}
	items := tool.ParseTodoItems(cur.TodoJSON)
	if len(items) == 0 {
		return ""
	}
	clip := func(t string) string {
		if r := []rune(t); len(r) > todoNoteTitleCap {
			return string(r[:todoNoteTitleCap]) + "…"
		}
		return t
	}
	if tri.Inherit || (tri.RunID != "" && cur.TodoRunID == tri.RunID) {
		lines := make([]string, 0, len(items))
		for _, it := range items {
			lines = append(lines, fmt.Sprintf("%s %s", tool.TodoMark(it.Status), clip(it.Title)))
		}
		return "（系统提示）本次任务的任务清单（用 todo_write 及时更新状态；结束回复前把清单收尾）——\n" + strings.Join(lines, "\n")
	}
	open := make([]string, 0, len(items))
	for _, it := range items {
		if tool.TodoOpen(it) {
			open = append(open, "· "+clip(it.Title))
		}
	}
	if len(open) == 0 {
		return ""
	}
	if len(open) > todoNoteOpenCap {
		open = append(open[:todoNoteOpenCap:todoNoteOpenCap], fmt.Sprintf("…（另有 %d 项）", len(open)-todoNoteOpenCap))
	}
	return "（系统提示）上一轮任务清单里未收尾的事项（仅供参考——是否继续由用户本轮指令决定；继续做请用 todo_write 重建清单）——\n" + strings.Join(open, "\n")
}
