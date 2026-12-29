package chat

// REQ-632-98e1/M440：平台基础 harness 提示词 + AGENTS.md 链。
// 现状（123 号 §1.1）：系统提示词=用户指令+注入段——无环境信息、无工具使用纪律、无 AGENTS.md
// 链；每个 agent 的「会不会用工具」全靠自配。本件：
//   ①基础提示词（带版本号，agent.use_base_prompt 默认开）置于 agent.instruction 之前——
//     四段：环境（工作目录/日期/平台）/ 工具纪律（先读后改/不编造/失败先查因）/ 输出纪律
//     （改动摘要+验证结果+未完成项）/ 平台资产入口；用户指令逐字保留其后；
//   ②AGENTS.md 链（有绑定目录即注入，不依赖开关）——根目录 AGENTS.md，单链预算 65536 字节
//     （越界截断+提示内标注；SafeJoin/符号链接逃逸拒绝）。
// 透镜：instructionSegments 新增 source=base_prompt / agentsmd 两段（版本号与字节数可见）。
// 边界：不做按子目录动态发现（dsh 经结构化触碰发现更深目录，本件只做根文件）；默认开改变
// 存量行为（可关——关闭=回归存量，用户指令逐字不变）。
//
// REQ-665-47f0（v2，2026-12-15）：执行纪律层升级——2026-12-15 负责任务差距归因（dsh 对照，
// 123 号 §6 T2 后续）：基础能力面 T2 已反超，体感差距主因在长任务纪律层（dsh 分段注册表
// 提示词：计划门/自主续跑/逐工具路由/后台 job 纪律）。v2=工具纪律增文件工具路由一条＋新增
// 执行纪律段（计划先行/查证不反问/持续推进不提前收工）＋后台任务段（job 纪律）——后两处的
// 工具引用按装配面条件注入（sc.ToolNames，nil=只注无条件句），避免给无 todo_write/run_command
// 的 agent（如平台助手）注入无效纪律。

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/ontoagents/ontoagents/backend/internal/fsutil"
	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// basePromptVersion 基础提示词版本（instructionSegments 与审计可见；改文案必升版）。
// v3（REQ-668-79d0/M478-79d0）：todo_write 子句补收尾纪律——每完成一项立即标 done、决定不做标
// cancelled、结束回复前把清单收尾（治「会话已结束、清单仍显示未完成」的纪律缺口）。
const basePromptVersion = "v3"

// agentsMDMaxBytes AGENTS.md 单链预算（dsh agent-instructions 同量级）。
const agentsMDMaxBytes = 65536

// basePromptHeader 段头（固定文案——instructionSegments 按前缀切分标注 source=base_prompt）。
const basePromptHeader = "\n# 平台执行约定（平台内置 " + basePromptVersion + "）"

// agentsMDHeader 段头（source=agentsmd）。
const agentsMDHeader = "\n# 项目指令（AGENTS.md）"

// basePromptFor 构造基础提示词（动态项：工作目录/日期/平台；ag.WorkDir 为空则环境段省目录）。
// REQ-665：toolSrc=装配面工具名→来源（composeInstructionWithScope 传 sc.ToolNames）——执行
// 纪律段与后台任务段按挂载工具条件注入；nil/缺键=只注无条件句。
func basePromptFor(workDir string, toolSrc map[string]string) string {
	var env strings.Builder
	fmt.Fprintf(&env, "- 当前日期时间：%s\n", time.Now().Format("2006-01-02 15:04 MST"))
	fmt.Fprintf(&env, "- 操作系统：%s/%s\n", runtime.GOOS, runtime.GOARCH)
	if workDir != "" {
		fmt.Fprintf(&env, "- 工作目录（文件工具安全根）：%s\n", workDir)
	}
	has := func(name string) bool {
		_, ok := toolSrc[name]
		return ok
	}
	var b strings.Builder
	b.WriteString(basePromptHeader + "\n\n## 环境\n" + env.String() + `
## 工具纪律
- 修改文件前先读取确认精确内容；优先 edit_file 小步修改，避免整文件重写；`)
	if has("read_file") && has("run_command") {
		b.WriteString(`
- 查看文件与搜索代码用 read_file/grep/glob 文件工具，不用 run_command 跑 cat/type/find 代替；`)
	}
	b.WriteString(`
- 不调用不存在的工具（工具名以本次装配清单为准）；工具返回错误是数据不是终点——按错误信息修正后继续；
- 命令/任务失败先看退出码与报错原因，修正后再重试，不盲目重复同一失败调用。

## 执行纪律
	- 多步任务先列计划再动手，按计划逐项推进`)
	if has("todo_write") {
		b.WriteString(`，计划与进度用 todo_write 维护并同步更新：每完成一项立即标 done，决定不做的标 cancelled，结束回复前把清单收尾（不留 pending/in_progress 就结束）`)
	}
	b.WriteString(`；
- 能用工具查证的信息（文件位置/当前行为/配置值）先查证，不向用户反问；
- 持续推进到完成或真正阻塞，不提前收工；完成后以实际运行结果自验再汇报。`)
	if has("job_output") {
		b.WriteString(`

## 后台任务
- 记下启动的每个后台任务 id，用 job_status/job_output 查询结果，不重复执行同一命令；等待期间先推进其他独立步骤，不忙等。`)
	}
	b.WriteString(`

## 输出纪律
- 完成后按「改动摘要 / 验证结果 / 未完成事项」分列汇报；验证以实际运行为准，不以推测代替；
- 对做不到、查不到、不确定的部分如实声明，不编造结果或数据。

## 平台资产
- 本体/知识库/技能等平台资产按已挂载工具访问；未挂载的能力如实告知用户，不虚构调用方式。`)
	return b.String()
}

// loadAgentsMD REQ-632②：读取绑定目录内 AGENTS.md（SafeJoin 防越界；65536 字节预算——
// 越界截断并在段内标注；文件缺失返回空串=不注入段）。仅根文件，不做子目录动态发现。
func loadAgentsMD(root string) string {
	if root == "" {
		return ""
	}
	full, err := fsutil.SafeJoin(root, "AGENTS.md")
	if err != nil {
		return "" // 越界（理论不可达——固定文件名）静默不注入
	}
	b, rerr := os.ReadFile(full)
	if rerr != nil {
		return ""
	}
	if len(b) > agentsMDMaxBytes {
		return agentsMDHeader + "\n" + string(b[:agentsMDMaxBytes]) +
			fmt.Sprintf("\n（AGENTS.md 已截断：原文 %d 字节，超出单链 %d 字节预算）", len(b), agentsMDMaxBytes)
	}
	return agentsMDHeader + "\n" + string(b)
}

// applyBasePromptAndAgentsMD REQ-632：组合前置段（开关开→基础提示词；有绑定目录→AGENTS.md）。
// REQ-665：toolSrc 透传 basePromptFor 条件纪律段。用户指令（inst）逐字保留——本函数只在其
// 前后追加平台段。
func applyBasePromptAndAgentsMD(ag *store.Agent, inst, workRoot string, toolSrc map[string]string) string {
	var b strings.Builder
	if ag == nil || ag.BasePromptOn() {
		b.WriteString(basePromptFor(workRoot, toolSrc))
	}
	if md := loadAgentsMD(workRoot); md != "" {
		b.WriteString(md)
	}
	head := b.String()
	if head == "" {
		return inst
	}
	return head + "\n\n" + inst
}
