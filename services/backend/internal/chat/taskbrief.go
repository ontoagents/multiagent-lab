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

// dockerTaskContext docker 沙箱后端的任务上下文（REQ-660/REQ-637 售后；场景方案 §5.8）：
// 会话绑定任务时取简报文本（含上游交付段）与生效工作目录——随运行请求下发（载荷 task_brief/
// task_work_dir），生效目录由容器启动按同路径挂载。与进程内装配同源（taskBrief/taskWorkDir）；
// 非任务会话两值皆空（容器行为与存量一致）。
func (s *Service) dockerTaskContext(conv *store.Conversation) (string, string) {
	if s == nil || s.Store == nil || conv == nil || conv.TaskID == nil || *conv.TaskID == "" {
		return "", ""
	}
	task, err := s.Store.GetTask(*conv.TaskID)
	if err != nil {
		return "", ""
	}
	var upstream []store.UpstreamItem
	if node, all, nerr := s.Store.TaskPlanNode(task); nerr == nil && node != nil {
		upstream = store.UpstreamDeliverables(all, node)
	}
	return taskBrief(task, upstream), taskWorkDir(task.WorkDir)
}

// taskBrief 任务简报段（透镜来源 task_brief）：标题/目标/验收标准＋交付块协议＋上游交付。
// 交付块由 REQ-639 解析成交付卡；「后台委派未全部完成不输出交付块」对应协调者自动回喂（REQ-640）。
// 上游交付（REQ-655-8c1b/M463-8c1b，兑现 124 号 §4.8:363「子任务简报自动附上游交付物」）：子任务生效
// 上游里已完成节点的交付摘要与产物路径——指针不是全文，全文由文件工具从工作目录按需读。团队负责人
// 的子任务同样适用。upstream 为空（顶层任务、上游未完成）不输出该段。
func taskBrief(t *store.Task, upstream []store.UpstreamItem) string {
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
	if len(upstream) > 0 {
		b.WriteString("上游交付（你依赖的子任务已完成——下面是摘要与产物路径，全文用文件工具从工作目录读取）：\n")
		for _, u := range upstream {
			line := "- 「" + u.Title + "」："
			if u.Summary != "" {
				line += u.Summary
			} else {
				line += "（未申报交付摘要）"
			}
			if len(u.Artifacts) > 0 {
				names := make([]string, 0, len(u.Artifacts))
				for _, a := range u.Artifacts {
					if a.Path != "" {
						names = append(names, a.Path)
					} else {
						names = append(names, a.Name)
					}
				}
				line += "（产物：" + strings.Join(names, "、") + "）"
			}
			b.WriteString(line + "\n")
		}
	}
	b.WriteString("交付要求：构成对任务的交付时，在回复末尾输出交付块\n" +
		"<deliverable>{\"summary\":\"…\",\"artifacts\":[\"…\"],\"unfinished\":[\"…\"],\"unverified\":[\"…\"]}</deliverable>\n" +
		"- 发起的后台委派尚未全部完成时，不输出交付块，改为声明等待。\n" +
		"- 未完成项、未验证项如实填写。\n")
	return b.String()
}
