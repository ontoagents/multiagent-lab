package chat

// REQ-637-6740/M445-6740 任务运行的装配面（124 号 §4.3）：任务简报段与任务工作目录。
// composeInstructionWithScope 是单智能体/协调者装配路径的共用指令组装点——任务绑定会话
// （conversation.task_id 非空）在此追加「# 当前任务」段；resolveWorkRoot 是文件工具安全根的单点，
// 任务目录在这里取得首位优先。校验沿项目绑定目录同口径（归一化＋绝对路径）。

import (
	"fmt"
	"strings"

	"github.com/ontoagents/ontoagents/backend/internal/fsutil"
	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// taskOf 任务绑定会话取任务；非任务会话或任务已删（SET NULL 竞态窗口）返回 nil。
func (a *Assembler) taskOf(conv *store.Conversation) *store.Task {
	if conv == nil || conv.TaskID == nil || *conv.TaskID == "" || a.Store == nil {
		return nil
	}
	task, err := a.Store.GetTask(*conv.TaskID)
	if err != nil {
		return nil
	}
	return task
}

// taskWorkDir 任务目录取值：归一化（~ 展开 / Windows 盘符）后须为绝对路径，否则回落空
// （=用智能体默认目录）——与项目 local_dir 入库校验同规则，不放松安全边界。
func taskWorkDir(dir string) string {
	d := fsutil.NormalizeDir(dir)
	if d == "" || d == "." || !fsutil.IsAbsDir(d) {
		return ""
	}
	return d
}

// TaskWorkDirOf 会话生效的任务工作目录（仅智能体任务会话；团队任务/非任务会话/未填或非法=空）。
// verify_on_stop 的验证目录与外部推理后端的 Cwd 同取此值——与装配期 resolveWorkRoot 首位一致。
func (a *Assembler) TaskWorkDirOf(conv *store.Conversation) string {
	if conv == nil || conv.Scope == "project" {
		return ""
	}
	task := a.taskOf(conv)
	if task == nil {
		return ""
	}
	return taskWorkDir(task.WorkDir)
}

// TaskWorkRootOf 任务生效的文件工具根目录（任务详情「上下文回执」的呈现数据）：已绑定会话按会话解析
// （任务目录 > 智能体目录；团队任务＝项目绑定目录）；未启动的任务按任务目录 > 负责人智能体目录解析。
// 与运行期 resolveWorkRoot 同一解析；解析不出返回空。
func (a *Assembler) TaskWorkRootOf(task *store.Task, conv *store.Conversation) string {
	if a == nil || task == nil || a.Store == nil {
		return ""
	}
	sc := assembleScope{}
	if conv != nil && conv.ProjectID != nil {
		sc.ProjectID = *conv.ProjectID
	}
	var ag *store.Agent
	switch {
	case conv != nil && conv.TaskID != nil:
		sc.TaskWorkDir = a.TaskWorkDirOf(conv)
		if conv.Scope == "agent" && conv.AgentID != nil {
			ag, _ = a.Store.GetAgent(*conv.AgentID)
		}
	case task.AssigneeType == store.AssigneeAgent:
		sc.TaskWorkDir = taskWorkDir(task.WorkDir)
		ag, _ = a.Store.GetAgent(task.AssigneeID)
	default:
		return ""
	}
	return a.resolveWorkRoot(sc, ag)
}

// TaskWorkRootOf 同 Assembler.TaskWorkRootOf（API 层入口；未装配 Assembler 返回空）。
func (s *Service) TaskWorkRootOf(task *store.Task, conv *store.Conversation) string {
	if s == nil || s.Assembler == nil {
		return ""
	}
	return s.Assembler.TaskWorkRootOf(task, conv)
}

// taskBrief 任务简报段（透镜来源 task_brief）：标题/目标/验收标准＋交付块协议。
// 交付块由 REQ-639 解析成交付卡；「后台委派未全部完成不输出交付块」对应协调者自动回喂（REQ-640）。
func taskBrief(t *store.Task) string {
	var b strings.Builder
	b.WriteString("\n\n# 当前任务\n")
	b.WriteString("标题：" + strings.TrimSpace(t.Title) + "\n")
	if d := strings.TrimSpace(t.Description); d != "" {
		b.WriteString("目标：" + d + "\n")
	}
	var acceptance []string
	for _, a := range t.Acceptance {
		if a = strings.TrimSpace(a); a != "" {
			acceptance = append(acceptance, a)
		}
	}
	if len(acceptance) > 0 {
		b.WriteString("验收标准：\n")
		for i, a := range acceptance {
			fmt.Fprintf(&b, "%d. %s\n", i+1, a)
		}
	}
	b.WriteString("交付要求：构成对任务的交付时，在回复末尾输出交付块\n" +
		"<deliverable>{\"summary\":\"…\",\"artifacts\":[\"…\"],\"unfinished\":[\"…\"],\"unverified\":[\"…\"]}</deliverable>\n" +
		"- 发起的后台委派尚未全部完成时，不输出交付块，改为声明等待。\n" +
		"- 未完成项、未验证项如实填写。\n")
	return b.String()
}
