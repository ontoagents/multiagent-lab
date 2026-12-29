package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	einotool "github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/components/tool/utils"

	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// REQ-202/M38 Harness 执行面：todo_write 原语（模型自写任务清单，进度外显的机器可读侧）。
// 存储：conversation.todo_json（全量覆写，REQ-204/M39 进度产物双轨的机器侧雏形）＋todo_run_id
// （REQ-668-79d0：最近写入它的运行——清单归属）；
// 过程可见：模型回执即清单渲染，前端经既有 tool.call/result 事件渲染（REQ-204 再做专用卡）。
//
// REQ-668-79d0/M478-79d0 生命周期补全（治「会话已结束、清单仍显示未完成」）：
//   - 状态词汇增 cancelled——决定不做的项有合规终态，不再只能停在 pending；
//   - full 模式 todos 传空数组=清空清单（原「不能为空」拒绝）；
//   - patch 合并保持基线顺序（原实现把变更项排到最前——每更新一次清单自己换序）；
//   - 按轮封存：新用户轮（InheritPrev=false）里，非本次运行写的清单视为已封存——patch 从空
//     开始，新项不再叠加在上一轮待办上；续跑（Resume/取消暂停/定时续跑）沿用现有清单。

var todoStatuses = map[string]bool{"pending": true, "in_progress": true, "done": true, "cancelled": true}

// TodoItem 清单项（conversation.todo_json 元素；todo_write 与 chat/api 消费面共用）。
type TodoItem struct {
	Title  string `json:"title"`
	Status string `json:"status"`
}

// ParseTodoItems 解析会话清单 JSON（空/非法/非数组返回 nil；缺 title 的项跳过）。
func ParseTodoItems(todoJSON string) []TodoItem {
	var arr []TodoItem
	if strings.TrimSpace(todoJSON) == "" || json.Unmarshal([]byte(todoJSON), &arr) != nil {
		return nil
	}
	out := make([]TodoItem, 0, len(arr))
	for _, it := range arr {
		if strings.TrimSpace(it.Title) != "" {
			out = append(out, it)
		}
	}
	return out
}

// TodoOpen 未收尾项（pending/in_progress）；done/cancelled 均为终态。
func TodoOpen(it TodoItem) bool {
	return it.Status == "pending" || it.Status == "in_progress"
}

type todoWriteIn struct {
	Todos []TodoItem `json:"todos" jsonschema:"required"`
	// REQ-385/M181 C2 增量有界化：patch=按 title 合并（只传变更项——长任务清单免全量重写，
	// 每次调用的 token 成本与清单长度解耦）；缺省 full=全量覆写（存量语义零变化）。
	Mode string `json:"mode,omitempty"`
}

// TodoTitleCap 单项标题上限（rune；有界化第二维——防超长标题膨胀存储与回执）。
const TodoTitleCap = 200

type todoWriteOut struct {
	Error      string   `json:"error,omitempty"` // 业务错误回执（参数/落库——文本回喂模型，不炸 run）
	Count      int      `json:"count"`
	Todos      []string `json:"todos"`
	Receipt    string   `json:"receipt"`
	SealedPrev bool     `json:"sealed_prev,omitempty"` // 本次写入按新用户轮封存了上一轮清单（patch 未继承）
}

// TodoDeps todo_write 依赖：会话清单落库（conversation.todo_json）。
type TodoDeps struct {
	Store          *store.Store
	ConversationID string
	// RunID 写入归属的运行（空=归属未知：沿封存前口径，patch 恒继承现有清单）。
	RunID string
	// InheritPrev 续跑语义（Resume/取消暂停/定时续跑）：现有清单作 patch 基线。
	// false=新用户轮：非本次运行写的清单视为已封存，patch 从空开始。
	InheritPrev bool
}

// seals 现有清单对本轮是否已封存：归属未知（RunID 空）或续跑一律不封存；否则只认本次运行写的清单。
func (d TodoDeps) seals(conv *store.Conversation) bool {
	if d.RunID == "" || d.InheritPrev {
		return false
	}
	return conv.TodoRunID != d.RunID
}

func TodoMark(status string) string {
	switch status {
	case "in_progress":
		return "[~]"
	case "done":
		return "[x]"
	case "cancelled":
		return "[-]"
	}
	return "[ ]"
}

func todoReceipt(items []TodoItem) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, fmt.Sprintf("%s %s", TodoMark(it.Status), it.Title))
	}
	return out
}

// NewTodoWriteTool 写任务清单：全量覆写当前会话的 todo 列表（pending/in_progress/done/cancelled），
// 返回渲染回执供模型确认；非破坏性（清单可随时重写或清空），状态词汇表受限。
func NewTodoWriteTool(deps TodoDeps) (einotool.BaseTool, error) {
	if deps.Store == nil {
		return nil, fmt.Errorf("todo_write 需要 Store")
	}
	return utils.InferTool("todo_write",
		"写当前会话的任务清单：逐项 {title, status}，status∈pending|in_progress|done|cancelled。mode 缺省 full=全量覆写（todos 传空数组=清空清单）；mode=\"patch\"=按 title 增量合并（只传变更项，其余保持原状）。多步任务先列清单，每完成一项立即标 done；决定不做的项标 cancelled。结束回复前把清单收尾：不要留着 pending/in_progress 就结束。用于向用户外显进度。",
		func(_ context.Context, in todoWriteIn) (*todoWriteOut, error) {
			mode := strings.TrimSpace(in.Mode)
			if mode != "" && mode != "full" && mode != "patch" {
				return &todoWriteOut{Error: fmt.Sprintf("mode 非法: %q（仅 full|patch）", in.Mode)}, nil
			}
			if len(in.Todos) > 50 {
				return &todoWriteOut{Error: "todo 数量上限 50"}, nil
			}
			if len(in.Todos) == 0 {
				if mode == "patch" {
					return &todoWriteOut{Error: "patch 模式 todos 不能为空（保持至少一项；清空清单请用 full 模式传空数组）"}, nil
				}
				if err := deps.Store.SaveConversationTodoRun(deps.ConversationID, "", deps.RunID); err != nil {
					return &todoWriteOut{Error: err.Error()}, nil
				}
				return &todoWriteOut{Count: 0, Todos: []string{}, Receipt: "清单已清空"}, nil
			}
			// REQ-385 C2：patch 模式——读现有清单按 title 合并（新项追加/已有项改状态），其余原状；
			// REQ-668：新用户轮里非本次运行写的清单已封存，不作基线。
			base := make([]TodoItem, 0, 8)
			sealedPrev := false
			if mode == "patch" {
				if conv, err := deps.Store.GetConversation(deps.ConversationID); err == nil && conv.TodoJSON != "" {
					if deps.seals(conv) {
						sealedPrev = true
					} else {
						_ = json.Unmarshal([]byte(conv.TodoJSON), &base)
					}
				}
			}
			clean := make([]TodoItem, 0, len(in.Todos))
			for i, it := range in.Todos {
				title := strings.TrimSpace(it.Title)
				if title == "" {
					return &todoWriteOut{Error: fmt.Sprintf("第 %d 项 title 为空", i+1)}, nil
				}
				if r := []rune(title); len(r) > TodoTitleCap {
					return &todoWriteOut{Error: fmt.Sprintf("第 %d 项 title 超上限（%d/%d rune）——拆短或并入描述", i+1, len(r), TodoTitleCap)}, nil
				}
				status := strings.TrimSpace(it.Status)
				if status == "" {
					status = "pending"
				}
				if !todoStatuses[status] {
					return &todoWriteOut{Error: fmt.Sprintf("第 %d 项 status 非法: %q（仅 pending|in_progress|done|cancelled）", i+1, it.Status)}, nil
				}
				clean = append(clean, TodoItem{Title: title, Status: status})
			}
			// patch 合并：基线项按原顺序原位更新状态，未涉及项保持原状，新项按传入顺序追加在末尾
			if mode == "patch" && len(base) > 0 {
				changed := make(map[string]TodoItem, len(clean))
				for _, it := range clean {
					changed[it.Title] = it
				}
				merged := make([]TodoItem, 0, len(base)+len(clean))
				seen := make(map[string]bool, len(base)+len(clean))
				for _, it := range base {
					if ni, ok := changed[it.Title]; ok {
						merged = append(merged, ni)
					} else {
						merged = append(merged, it)
					}
					seen[it.Title] = true
				}
				for _, it := range clean {
					if !seen[it.Title] {
						merged = append(merged, it)
						seen[it.Title] = true
					}
				}
				if len(merged) > 50 {
					return &todoWriteOut{Error: fmt.Sprintf("合并后 todo 数量超上限 50（现 %d）——清理已完成项", len(merged))}, nil
				}
				clean = merged
			}
			b, err := json.Marshal(clean)
			if err != nil {
				return &todoWriteOut{Error: err.Error()}, nil
			}
			if err := deps.Store.SaveConversationTodoRun(deps.ConversationID, string(b), deps.RunID); err != nil {
				return &todoWriteOut{Error: err.Error()}, nil
			}
			out := todoReceipt(clean)
			receipt := strings.Join(out, "\n")
			if sealedPrev {
				receipt += "\n（上一轮清单已封存，本轮清单从空开始；其中未收尾的事项如需继续请显式重建）"
			}
			return &todoWriteOut{Count: len(clean), Todos: out, Receipt: receipt, SealedPrev: sealedPrev}, nil
		})
}
