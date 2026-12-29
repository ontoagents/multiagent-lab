package tool

import "context"

// REQ-668-79d0/M478-79d0：本次运行与任务清单的归属关系（沿 WithCaller 注入先例，定义在 tool 包避免环）。
// runner 在装配前写入：RunID=本次运行；Inherit=true=续跑语义（Resume/取消暂停/定时续跑——沿用
// 现有清单），false=新用户轮（非本次运行写的清单视为已封存）。装配期 stepFileTools（todo_write
// 的归属与 patch 基线）与 buildRunContext（清单回注）读取。非运行期（单测/工具预览）无值。

// TodoRunInfo 本次运行的任务清单归属。
type TodoRunInfo struct {
	RunID   string
	Inherit bool // 续跑语义：现有清单作 patch 基线并回注上下文
}

type todoRunKey struct{}

// WithTodoRun 在 ctx 上挂本次运行的清单归属（runner 专用写入点）。
func WithTodoRun(ctx context.Context, info TodoRunInfo) context.Context {
	if ctx == nil {
		return ctx
	}
	return context.WithValue(ctx, todoRunKey{}, info)
}

// WithTodoInherit 调用方标记本次运行按续跑语义处理任务清单——经通用 Run 入口发起的续跑
// （定时续跑等）在 ctx 上预设；runOnce 保留该标记并补 RunID。
func WithTodoInherit(ctx context.Context) context.Context {
	info, _ := TodoRunFromContext(ctx)
	info.Inherit = true
	return context.WithValue(ctx, todoRunKey{}, info)
}

// TodoRunFromContext 读取本次运行的清单归属；非运行期 ok=false。
func TodoRunFromContext(ctx context.Context) (TodoRunInfo, bool) {
	if ctx == nil {
		return TodoRunInfo{}, false
	}
	info, ok := ctx.Value(todoRunKey{}).(TodoRunInfo)
	return info, ok
}
