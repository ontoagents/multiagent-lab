// Context 域：系统提示词装配——技能注入、基础提示词与 AGENTS.md 链前置（REQ-632）、
// 能力纪律段（onchat/onto_ops）、任务简报段（REQ-637）、instructionSegments 透镜切分（REQ-311 A2）。
// REQ-676-ff89/M486-ff89 分域归位：自 assembler.go 语句逐字搬移，零行为变更。
package chat

import (
	"sort"
	"strings"

	"github.com/ontoagents/ontoagents/backend/internal/fsutil"
	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// composeInstruction 技能注入后的最终系统提示词（§6.12；无 Composer/无技能时即原指令）。
func (a *Assembler) composeInstruction(ag *store.Agent) string {
	if a.Composer == nil {
		return ag.Instruction
	}
	return a.Composer.ComposeInstruction(ag)
}

// onchatDiscipline REQ-360/M161：对话建本体内置纪律段（92 号附录 A 六条 + 防误触发两条，
// 03 §2.54 A——引导段从「用户手工粘贴」退役为系统内置）。能力开关 on 时随装配注入；
// 段头「# 对话建本体纪律（OntoChat）」为固定文案，instructionSegments 按此切分标注 source=onchat。
func onchatDiscipline(ag *store.Agent) string {
	if ag == nil || ag.OnchatMode == "" {
		return ""
	}
	mode := "guided=分步访谈（story 起，推荐）"
	if ag.OnchatMode != "guided" {
		mode = ag.OnchatMode + "=快速模式（cq 起）"
	}
	return "\n\n# 对话建本体纪律（OntoChat）\n" +
		"你具备本体构建专项能力（ontochat_* 工具组，对接本体构建平面）。执行纪律：\n" +
		"1. 防误触发：开始前必须确认对方确有构建意图与领域主题；对方仅在咨询本体概念或平台用法时，不得拉起构建会话。\n" +
		"2. 接到「建本体/建知识结构」类请求：用 ontochat_start 建会话（mode 缺省 " + mode + "），按返回引导卡开场，一次只问一个问题。\n" +
		"3. CQ 候选必须列号呈现（CQ-1、CQ-2…），逐条等用户确认/修改/删除，不得自行取舍后直接推进。\n" +
		"4. 草稿生成后，向用户完整转述质量报告三维分与主要结构（概念/关系/实例数量与层级要点）。\n" +
		"5. ontochat_save 前必须：展示入库内容清单 → 明确询问「确认入库吗」→ 得到肯定答复才可调用（confirm_note 必填）；入库失败时逐条转述门禁明细，不得隐瞒或淡化。\n" +
		"6. 用户随时可跳出引导模板自由表达，你跟随用户节奏，但上述确认纪律不因自由对话豁免。\n" +
		"7. 工具返回错误（如构建平面不可达）时如实转述错误信息与建议操作，不得编造结果；会话搁置为合法终态，不引导删除。"
}

// ontoOpsDiscipline REQ-366/M164：本体操作工具内置纪律段（能力开关 onto_ops on 时随装配注入）。
// 段头「# 本体操作纪律（OntoOps）」为固定文案，instructionSegments 按此切分标注 source=onto_ops。
func ontoOpsDiscipline(ag *store.Agent) string {
	if ag == nil || !ag.OntoOps {
		return ""
	}
	return "\n\n# 本体操作纪律（OntoOps）\n" +
		"你具备本体操作专项能力（spec_* / cq_benchmark_* 工具组，操作本体构建平面资产）。执行纪律：\n" +
		"1. 查询运行引擎用 get_concept/list_instances/sparql_query；修改资产用 spec_* 工具（读编辑态 spec，不是运行引擎图）。\n" +
		"2. 修改前先 spec_get 了解现状；upsert 按名定位（不存在则新增、已存在只更新传入字段），删除被引用元素会被校验拒绝——按回喂的 path 定位明细逐条处理，不得隐瞒。\n" +
		"3. 所有写操作经版本门禁与校验管线（若遇版本冲突 SPEC_VERSION_CONFLICT，重新发起即可基于最新版本重读再改）；写类操作会触发审批，等待期间不得重复调用。\n" +
		"4. spec_validate/spec_quality_check 用于保存前自检；错误定位（path 如 concepts[2].parents[0]）如实转述给用户。\n" +
		"5. cq_benchmark_run 报告三率如实转述：跨域本体 gold 对齐低是预期信号不是缺陷；等待超时用返回的 job_id 续查，不得编造评测结果。\n" +
		"6. 工具返回错误（如构建平面不可达）时如实转述，不得编造保存成功。"
}

// composeInstructionWithScope 技能注入 + 项目本地目录说明（REQ-101/102）。
// 项目会话且绑定 local_dir 时，告知模型可通过 list_files/read_file/save_file 访问目录内文件，
// 并给出绑定目录的绝对路径（与工具根解析同一归一化规则）。
func (a *Assembler) composeInstructionWithScope(ag *store.Agent, sc assembleScope) string {
	inst := a.composeInstruction(ag)
	// REQ-632-98e1/M440：基础 harness 提示词前置（agent.use_base_prompt 默认开）+ AGENTS.md 链
	// （绑定目录内 AGENTS.md，65536 字节预算）——用户指令逐字保留其后；REQ-665 条件纪律段
	// 依据 sc.ToolNames（装配路径回填）
	inst = applyBasePromptAndAgentsMD(ag, inst, a.resolveWorkRoot(sc, ag), sc.ToolNames)
	// REQ-360/M161：对话建本体能力开关 on 时注入内置纪律段（source=onchat，单 Agent/协调者/成员三路径共用）
	inst += onchatDiscipline(ag)
	// REQ-366/M164：本体操作能力开关 on 时注入内置纪律段（source=onto_ops，三路径共用）
	inst += ontoOpsDiscipline(ag)
	// REQ-637-6740/M445：任务简报段＋任务工作目录说明（任务绑定会话才有；透镜来源 task_brief/task_workdir）
	// REQ-655-8c1b：子任务简报附上游交付摘要
	if sc.Task != nil {
		inst += taskBrief(sc.Task, sc.Upstream)
	}
	if sc.TaskWorkDir != "" {
		inst += "\n\n# 任务工作目录\n" +
			"本任务已指定工作目录：" + sc.TaskWorkDir + "\n" +
			"- read_file / write_file / edit_file / grep / glob 的根目录即该目录；\n" +
			"- 路径为该目录下的相对路径，不要访问该目录之外的文件。"
	}
	if sc.ProjectID == "" || a.FilesRoot == "" || a.Store == nil {
		return inst
	}
	p, err := a.Store.GetProject(sc.ProjectID)
	if err != nil || p == nil || p.LocalDir == "" {
		return inst
	}
	dir := fsutil.NormalizeDir(p.LocalDir)
	if !fsutil.IsAbsDir(dir) {
		return inst
	}
	return inst + "\n\n# 项目本地目录\n" +
		"本项目已绑定本地目录：" + dir + "\n" +
		"- list_files：列出目录（或子目录）下的文件与子目录；\n" +
		"- read_file：读取目录内文本文件内容（≤1MB）；\n" +
		"- save_file：把生成内容保存为目录内文件。\n" +
		"所有路径均为该目录下的相对路径，不要访问该目录之外的文件。"
}

// instructionSegments REQ-311 A2：把最终系统提示词按装配来源切分为有序分段（提示词装配透镜）。
// 注入段头为平台自有的固定文案（skill.Composer / composeInstructionWithScope / buildOne
// guide 注入 / REQ-360 onchatDiscipline），按前缀匹配切分；未命中任何段头时退化为单一 base 段。
// 文本=原文切片不加工，chars=rune 数——前端装配卡逐段渲染「来源 · 字数 + 可展开全文」，
// 治「四段拼接哪段来自哪全黑盒」。
func instructionSegments(inst string) []map[string]any {
	type mark struct {
		source string
		idx    int
	}
	marks := make([]mark, 0, 5)
	for _, h := range []struct{ source, head string }{
		{"base_prompt", "\n# 平台执行约定（平台内置 " + basePromptVersion + "）"}, // REQ-632-98e1/M440
		{"agentsmd", "\n# 项目指令（AGENTS.md）"},
		{"skills", "\n# 启用技能（正文按需加载）"},
		{"project_dir", "\n# 项目本地目录"},
		{"task_brief", "\n# 当前任务"},     // REQ-637-6740：任务简报段
		{"task_workdir", "\n# 任务工作目录"}, // REQ-637-6740：任务工作目录说明
		{"ontology_guide", "\n# 本体运行方案指引"},
		{"onchat", "\n# 对话建本体纪律（OntoChat）"},
		{"onto_ops", "\n# 本体操作纪律（OntoOps）"},
	} {
		if i := strings.Index(inst, h.head); i >= 0 {
			marks = append(marks, mark{h.source, i})
		}
	}
	sort.Slice(marks, func(i, j int) bool { return marks[i].idx < marks[j].idx })
	segs := make([]map[string]any, 0, len(marks)+1)
	add := func(source, text string) {
		t := strings.TrimSpace(text)
		if t == "" {
			return
		}
		segs = append(segs, map[string]any{"source": source, "chars": len([]rune(t)), "text": t})
	}
	if len(marks) == 0 {
		add("base", inst)
		return segs
	}
	if marks[0].idx > 0 {
		add("base", inst[:marks[0].idx])
	}
	for i, m := range marks {
		end := len(inst)
		if i+1 < len(marks) {
			end = marks[i+1].idx
		}
		add(m.source, inst[m.idx:end])
	}
	return segs
}
