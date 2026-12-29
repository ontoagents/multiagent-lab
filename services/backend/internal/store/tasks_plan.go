package store

// REQ-642-c3b2/M450-c3b2 分层任务通用机制（124 号 §4.8）：「计划」这一个结构——路线图＝全程
// 阶段名与门；subtasks 只在轮到该阶段时填实。机制校验：阶段 ≤8、单阶段已落实子任务 ≤8、
// 每个子任务 goal 与 acceptance 非空、gate ∈ {confirm, auto}。场景知识不进代码（工作流技能
// 是 T8 的普通技能）。
//
// REQ-654-e9bf/M462-e9bf 任务依赖调度（场景方案 §5.1）：分层计划的严格超集——任意阶段可以预填节点
// 并声明依赖，调度器按就绪集推进；没有依赖的节点行为不变（第一阶段确认即就绪，其余阶段等上一阶段
// 了结），存量计划零迁移。节点与任务行的映射写回计划 JSON（节点持久化方案 A——计划是节点的唯一
// 来源，任务表不加列）。机制不含场景词汇。
//
// REQ-655-8c1b/M463-8c1b 依赖产物流（场景方案 §5.2）：子任务的生效上游（显式依赖，没写依赖时取
// 上一阶段）里已完成的交付摘要，注入子任务简报。

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/ontoagents/ontoagents/backend/internal/workflow"
)

// 阶段门取值。
const (
	GateConfirm = "confirm" // 各子任务经用户确认（manual）
	GateAuto    = "auto"    // 子任务建为 confirm_mode=auto（跑完即 done）
)

// 计划结构上限（124 号 §4.8 机制校验）。
const (
	PlanStageCap   = 8
	PlanSubtaskCap = 8
	PlanSummaryCap = 2000
	PlanSubGoalCap = 2000
)

// StageSubtask 计划中的子任务描述（由服务端落实为 task 行）。
type StageSubtask struct {
	Title        string   `json:"title"`
	Kind         string   `json:"kind,omitempty"`
	AssigneeType string   `json:"assignee_type,omitempty"` // 空=agent
	AssigneeID   string   `json:"assignee_id,omitempty"`
	Goal         string   `json:"goal"`
	Acceptance   []string `json:"acceptance"`
	Parallel     bool     `json:"parallel,omitempty"` // 无消费方（保留字段，兼容既有计划 JSON）
	// REQ-654-e9bf/M462-e9bf：节点标识、依赖与落实回写。存量计划没有这些字段——标识按「s阶段序n序」
	// 取默认值，没有依赖的节点行为不变。
	ID        string   `json:"id,omitempty"`         // 计划内稳定标识（留空由服务端补）
	DependsOn []string `json:"depends_on,omitempty"` // 只能引用同阶段或更早阶段的节点
	TaskID    string   `json:"task_id,omitempty"`    // 落实后回写
	Launched  bool     `json:"launched,omitempty"`   // 调度器首次启动后置位——之后是否再启动由用户决定
	Skipped   bool     `json:"skipped,omitempty"`    // 受阻节点被用户跳过（计为终态，不阻塞整体确认）
}

// StageGate 阶段（路线图行）：名称＋门＋子任务清单（计划期预填，或轮到时填实）。
type StageGate struct {
	Name     string         `json:"name"`
	Gate     string         `json:"gate"`
	Subtasks []StageSubtask `json:"subtasks,omitempty"`
}

// StagePlan 编排器的结构化输出（落 task.plan）。
type StagePlan struct {
	Complexity string      `json:"complexity"`
	Split      bool        `json:"split"`
	SkillID    string      `json:"skill_id,omitempty"`
	Stages     []StageGate `json:"stages"`
}

// PlanNodeRef 计划节点定位（阶段序与阶段内序，均 0 起）。
type PlanNodeRef struct {
	Stage int
	Index int
}

// DefaultNodeID 节点缺省标识「s阶段序n序」（阶段与序号均 1 起）。
func DefaultNodeID(stageIdx, subIdx int) string {
	return fmt.Sprintf("s%dn%d", stageIdx+1, subIdx+1)
}

// PlanNodeID 节点生效标识：计划内填了就用填的，否则取缺省标识。
func PlanNodeID(stageIdx, subIdx int, sub StageSubtask) string {
	if id := strings.TrimSpace(sub.ID); id != "" {
		return id
	}
	return DefaultNodeID(stageIdx, subIdx)
}

// NormalizePlan 给没有标识的节点补缺省标识——计划落库前调用，保证依赖引用与落实回写有稳定键。
// 返回是否有改动。
func NormalizePlan(p *StagePlan) bool {
	changed := false
	for i := range p.Stages {
		for j := range p.Stages[i].Subtasks {
			if strings.TrimSpace(p.Stages[i].Subtasks[j].ID) == "" {
				p.Stages[i].Subtasks[j].ID = DefaultNodeID(i, j)
				changed = true
			}
		}
	}
	return changed
}

// ValidatePlan 机制校验（124 号 §4.8 四条＋REQ-654-e9bf 依赖四条）：阶段 ≤8、单阶段子任务 ≤8、每个
// 子任务 goal 与 acceptance 非空、gate ∈ {confirm, auto}；节点标识唯一、依赖引用存在、只许依赖同阶段
// 或更早阶段的节点、无环（环检测经 workflow.FindCycle 借用——仓库内只此一个环检测器）。split=false
// 仅校验 stages 为空。不合规返回人话错误（编排器工具据此退回重出一次；仍不合规降级为不拆分并在
// 时间线标注——降级动作在调用方）。
func ValidatePlan(p *StagePlan) error {
	if p == nil {
		return fmt.Errorf("计划为空")
	}
	if !p.Split {
		if len(p.Stages) > 0 {
			return fmt.Errorf("split=false 时不应携带阶段")
		}
		return nil
	}
	if len(p.Stages) == 0 {
		return fmt.Errorf("split=true 时至少需要一个阶段")
	}
	if len(p.Stages) > PlanStageCap {
		return fmt.Errorf("阶段数 %d 超上限 %d", len(p.Stages), PlanStageCap)
	}
	for i, st := range p.Stages {
		if StringBlank(st.Name) {
			return fmt.Errorf("阶段 %d 缺名称", i+1)
		}
		if st.Gate != GateConfirm && st.Gate != GateAuto {
			return fmt.Errorf("阶段 %d 的门 %q 非法（confirm|auto）", i+1, st.Gate)
		}
		for j, sub := range st.Subtasks {
			if StringBlank(sub.Title) {
				return fmt.Errorf("阶段 %d 子任务 %d 缺标题", i+1, j+1)
			}
			if StringBlank(sub.Goal) {
				return fmt.Errorf("阶段 %d 子任务 %d 缺 goal", i+1, j+1)
			}
			if len(sub.Acceptance) == 0 {
				return fmt.Errorf("阶段 %d 子任务 %d 缺验收标准", i+1, j+1)
			}
			for _, a := range sub.Acceptance {
				if StringBlank(a) {
					return fmt.Errorf("阶段 %d 子任务 %d 验收标准含空行", i+1, j+1)
				}
			}
			switch sub.AssigneeType {
			case "", AssigneeAgent, AssigneeProject:
			default:
				return fmt.Errorf("阶段 %d 子任务 %d 的负责人类型 %q 非法（agent|project）", i+1, j+1, sub.AssigneeType)
			}
			if sub.AssigneeType == AssigneeProject && StringBlank(sub.AssigneeID) {
				return fmt.Errorf("阶段 %d 子任务 %d 指派团队缺 project id", i+1, j+1)
			}
		}
		if len(st.Subtasks) > PlanSubtaskCap {
			return fmt.Errorf("阶段 %d 子任务数 %d 超上限 %d", i+1, len(st.Subtasks), PlanSubtaskCap)
		}
	}
	return validatePlanDeps(p)
}

// validatePlanDeps 依赖校验四条：标识唯一、依赖引用存在、只许向前依赖、无环。
func validatePlanDeps(p *StagePlan) error {
	pos := map[string]PlanNodeRef{}
	order := []string{}
	for i, st := range p.Stages {
		for j := range st.Subtasks {
			id := PlanNodeID(i, j, st.Subtasks[j])
			if prev, dup := pos[id]; dup {
				return fmt.Errorf("子任务标识 %q 重复（阶段 %d 子任务 %d 与阶段 %d 子任务 %d）——请给每个子任务不同的 id",
					id, prev.Stage+1, prev.Index+1, i+1, j+1)
			}
			pos[id] = PlanNodeRef{Stage: i, Index: j}
			order = append(order, id)
		}
	}
	var edges [][2]string
	for i, st := range p.Stages {
		for j, sub := range st.Subtasks {
			self := PlanNodeID(i, j, sub)
			for _, d := range sub.DependsOn {
				d = strings.TrimSpace(d)
				ref, ok := pos[d]
				if !ok {
					if d == "" {
						return fmt.Errorf("阶段 %d 子任务 %d 的 depends_on 含空标识", i+1, j+1)
					}
					return fmt.Errorf("阶段 %d 子任务 %d 依赖的节点 %q 不存在——depends_on 只能引用本计划内子任务的 id", i+1, j+1, d)
				}
				if ref.Stage > i {
					return fmt.Errorf("阶段 %d 子任务 %d 依赖了后面阶段的节点 %q——只能依赖同阶段或更早阶段的节点", i+1, j+1, d)
				}
				edges = append(edges, [2]string{self, d})
			}
		}
	}
	if cyc := workflow.FindCycle(order, edges); cyc != "" {
		return fmt.Errorf("依赖成环：%s", cyc)
	}
	return nil
}

// StringBlank 空白判断（strings.TrimSpace 的轻量别名，便于本文件内多处使用）。
func StringBlank(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != ' ' && s[i] != '\t' && s[i] != '\n' && s[i] != '\r' {
			return false
		}
	}
	return true
}

// ParseStagePlan 从 task.plan 列解析（空列=nil）。
func ParseStagePlan(raw json.RawMessage) (*StagePlan, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var p StagePlan
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

// SetTaskPlan 落 task.plan 列（编排器 plan_propose／服务端降级路径共用）。只写 plan 列。
func (s *Store) SetTaskPlan(taskID string, p *StagePlan) error {
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	res, err := s.DB.Exec(`UPDATE task SET plan=? WHERE id=?`, string(b), taskID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetTaskPlanIfUnchanged 计划列的乐观锁写入（REQ-654：计划 JSON 是节点的唯一来源，调度器落实回写、
// 受阻处置、编排器 subtask_create 都改它——编排器工具不持调度锁，用「读到时的旧值」做 compare-and-set，
// 后写者不覆盖先写者）。返回是否写入；false=计划已被别处改写，调用方应按最新计划重试。
func (s *Store) SetTaskPlanIfUnchanged(taskID string, oldRaw json.RawMessage, p *StagePlan) (bool, error) {
	b, err := json.Marshal(p)
	if err != nil {
		return false, err
	}
	res, err := s.DB.Exec(`UPDATE task SET plan=? WHERE id=? AND plan=?`, string(b), taskID, string(oldRaw))
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		// 没写进去：任务不存在，还是计划被改写过
		if _, err := s.GetTask(taskID); err != nil {
			return false, err
		}
		return false, nil
	}
	return true, nil
}

// execer INSERT 执行面的最小抽象（*sql.DB 与 *sql.Tx 同 satisfies——单行插入与事务内插入共用）。
type execer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

// planTaskRow 计划节点落实为任务行的取值（CreateSubtask 与 FulfilPlanNodes 共用）：状态恒 todo，
// 启动随调用方；负责人缺省继承父任务（节点显式指派智能体或团队则取节点）；confirm_mode 按阶段门
// （auto 门=子任务跑完即 done）；work_dir 继承父任务（设计文档与代码落在同一处，124 号 §4.8）。
func planTaskRow(parent *Task, stageNo, idx int, sub StageSubtask, gate string) *Task {
	acceptance := sub.Acceptance
	if acceptance == nil {
		acceptance = []string{}
	}
	assigneeType, assigneeID := AssigneeAgent, parent.AssigneeID
	switch {
	case sub.AssigneeType == AssigneeProject && sub.AssigneeID != "":
		assigneeType, assigneeID = AssigneeProject, sub.AssigneeID
	case strings.TrimSpace(sub.AssigneeID) != "":
		assigneeID = sub.AssigneeID
	}
	confirmMode := ConfirmManual
	if gate == GateAuto {
		confirmMode = ConfirmAuto
	}
	return &Task{
		EngineeringID: parent.EngineeringID,
		Title:         sub.Title,
		Description:   sub.Goal,
		Acceptance:    acceptance,
		Status:        TaskTodo,
		AssigneeType:  assigneeType,
		AssigneeID:    assigneeID,
		ConfirmMode:   confirmMode,
		WorkDir:       parent.WorkDir,
		ParentID:      parent.ID,
		StageNo:       stageNo,
		Kind:          sub.Kind,
		Position:      float64(idx),
	}
}

// insertTaskRow 插入一行任务（taskInsertCols 列序）。
func insertTaskRow(ex execer, t *Task) error {
	acc, _ := json.Marshal(t.Acceptance)
	ts := now()
	if t.ID == "" {
		t.ID = NewID()
	}
	_, err := ex.Exec(`INSERT INTO task (`+taskInsertCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		t.ID, t.EngineeringID, t.Title, t.Description, string(acc), t.Status, t.WaitingKind, t.AssigneeType, t.AssigneeID,
		t.ConfirmMode, t.WorkDir, t.ConversationID, rawJSON(t.Deliverable), t.WakeCount, engBindVal(&t.ParentID), t.StageNo,
		t.Kind, rawJSON(t.Plan), t.Position, ts, ts, t.DoneAt, t.CancelledAt, t.SkillID)
	return err
}

// CreateSubtask 落实一个阶段子任务（不经计划回写——手工建子任务的底层入口；计划驱动的落实走
// FulfilPlanNodes）：parent_id/stage_no/kind 落列；work_dir 空=继承父任务。
func (s *Store) CreateSubtask(parent *Task, stageNo int, sub StageSubtask) (*Task, error) {
	row := planTaskRow(parent, stageNo, 0, sub, GateConfirm)
	row.ID = NewID()
	if err := insertTaskRow(s.DB, row); err != nil {
		return nil, err
	}
	return s.GetTask(row.ID)
}

// FulfilPlanNodes 按计划落实一组节点（REQ-654-e9bf：调度器与路线图确认的唯一落实路径）：建 task 行，
// 并把任务 id 与启动标记回写计划节点，同一事务提交——不留「有任务行、没回写」的中间态，重启后不会
// 重复落实。refs 须指向未落实、未跳过的节点（否则报错，整批不落）。同时把父任务的 stage_no 抬到
// 不低于所落实的阶段（阶段指针列保留给既有读方）。
//
// 计划以事务内重读的库内副本为准（调用方手里的 plan 只用来取「期望落实的节点标识」）：编排器的
// subtask_create 不持调度锁，可能与调度器并发改写计划 JSON——标识对不上（阶段被改写）即放弃，
// 库内已有的落实回写不会被调用方的旧副本覆盖。返回建好的子任务行，顺序同 refs。
func (s *Store) FulfilPlanNodes(parentID string, plan *StagePlan, refs []PlanNodeRef) ([]*Task, error) {
	if plan == nil || len(refs) == 0 {
		return nil, fmt.Errorf("没有要落实的节点")
	}
	expected := make([]string, len(refs))
	for k, ref := range refs {
		if ref.Stage < 0 || ref.Stage >= len(plan.Stages) || ref.Index < 0 || ref.Index >= len(plan.Stages[ref.Stage].Subtasks) {
			return nil, fmt.Errorf("节点定位越界：阶段 %d 子任务 %d", ref.Stage+1, ref.Index+1)
		}
		expected[k] = PlanNodeID(ref.Stage, ref.Index, plan.Stages[ref.Stage].Subtasks[ref.Index])
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	parent, err := scanTask(tx.QueryRow(`SELECT `+taskCols+` FROM task WHERE id=?`, parentID))
	if err != nil {
		return nil, err
	}
	cur, err := ParseStagePlan(parent.Plan)
	if err != nil || cur == nil || !cur.Split {
		return nil, fmt.Errorf("计划已被并发改写，请重试")
	}
	NormalizePlan(cur)
	rows := make([]*Task, 0, len(refs))
	maxStage := 0
	for k, ref := range refs {
		if ref.Stage >= len(cur.Stages) || ref.Index >= len(cur.Stages[ref.Stage].Subtasks) {
			return nil, fmt.Errorf("计划已被并发改写，请重试")
		}
		node := &cur.Stages[ref.Stage].Subtasks[ref.Index]
		if PlanNodeID(ref.Stage, ref.Index, *node) != expected[k] {
			return nil, fmt.Errorf("计划已被并发改写，请重试")
		}
		if node.TaskID != "" || node.Skipped {
			return nil, fmt.Errorf("子任务「%s」已落实或已跳过", node.Title)
		}
		rows = append(rows, planTaskRow(parent, ref.Stage+1, ref.Index, *node, cur.Stages[ref.Stage].Gate))
		if ref.Stage+1 > maxStage {
			maxStage = ref.Stage + 1
		}
	}
	for i, ref := range refs {
		rows[i].ID = NewID()
		if err := insertTaskRow(tx, rows[i]); err != nil {
			return nil, err
		}
		node := &cur.Stages[ref.Stage].Subtasks[ref.Index]
		node.TaskID = rows[i].ID
		node.Launched = true
	}
	raw, err := json.Marshal(cur)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`UPDATE task SET plan=?, stage_no=MAX(stage_no, ?), updated_at=? WHERE id=?`, string(raw), maxStage, now(), parentID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	created := make([]*Task, 0, len(rows))
	for _, r := range rows {
		t, err := s.GetTask(r.ID)
		if err != nil {
			return created, err
		}
		created = append(created, t)
	}
	return created, nil
}

// FulfilPlanStage 按计划落实整个阶段（REQ-642 的落实入口；REQ-654 起是 FulfilPlanNodes 的便捷包装——
// 取该阶段全部节点，门取自计划）。stageNo 从 1 起。
func (s *Store) FulfilPlanStage(parent *Task, stageNo int, _ []StageSubtask, _ string) ([]*Task, error) {
	latest, err := s.GetTask(parent.ID)
	if err != nil {
		return nil, err
	}
	plan, err := ParseStagePlan(latest.Plan)
	if err != nil {
		return nil, err
	}
	if plan == nil || !plan.Split || stageNo < 1 || stageNo > len(plan.Stages) || len(plan.Stages[stageNo-1].Subtasks) == 0 {
		return nil, fmt.Errorf("阶段 %d 与计划不匹配，无法整阶段落实", stageNo)
	}
	refs := make([]PlanNodeRef, len(plan.Stages[stageNo-1].Subtasks))
	for i := range refs {
		refs[i] = PlanNodeRef{Stage: stageNo - 1, Index: i}
	}
	return s.FulfilPlanNodes(parent.ID, plan, refs)
}

// SetPlanNodeSkipped 跳过（skipped=true）或撤销跳过一个未落实的节点——受阻节点的人工处置之一。
// 调用方须持有父任务级调度锁；写入走乐观锁（编排器工具不持该锁，后写不覆盖）。
func (s *Store) SetPlanNodeSkipped(parentID, nodeID string, skipped bool) error {
	parent, err := s.GetTask(parentID)
	if err != nil {
		return err
	}
	plan, err := ParseStagePlan(parent.Plan)
	if err != nil || plan == nil || !plan.Split {
		return &HTTPError{Status: 409, Msg: "该任务没有拆分计划"}
	}
	for i, st := range plan.Stages {
		for j := range st.Subtasks {
			node := &st.Subtasks[j]
			if PlanNodeID(i, j, *node) != nodeID {
				continue
			}
			if node.TaskID != "" {
				return &HTTPError{Status: 409, Msg: "子任务「" + node.Title + "」已落实——已落实的子任务用「取消任务」"}
			}
			if node.Skipped == skipped {
				return nil
			}
			node.Skipped = skipped
			ok, err := s.SetTaskPlanIfUnchanged(parentID, parent.Plan, plan)
			if err != nil {
				return err
			}
			if !ok {
				return &HTTPError{Status: 409, Msg: "计划刚被更新（有子任务落实或编排器写入了新节点）——刷新后重试"}
			}
			return nil
		}
	}
	return &HTTPError{Status: 404, Msg: "计划中没有节点 " + nodeID}
}

// HasTaskStatusLog 任务是否有过状态记录（调度器区分「启动中（落实后运行尚未开始）」与「被用户停止后
// 回到待开始」——前者计入并发占用，后者不计）。
func (s *Store) HasTaskStatusLog(taskID string) (bool, error) {
	var n int
	err := s.DB.QueryRow(`SELECT COUNT(*) FROM task_status_log WHERE task_id = ?`, taskID).Scan(&n)
	return n > 0, err
}

// StageSubtasks 阶段子任务清单（父任务某阶段的全部子任务，看板序）。
func (s *Store) StageSubtasks(parentID string, stageNo int) ([]*Task, error) {
	return s.ListTasks(TaskFilter{ParentID: parentID, StageNo: stageNo})
}

// StageIncompleteCount 阶段内未 done 子任务数（阶段完成检测：0=完成）。
func (s *Store) StageIncompleteCount(parentID string, stageNo int) (int, error) {
	var n int
	err := s.DB.QueryRow(`SELECT COUNT(*) FROM task WHERE parent_id=? AND stage_no=? AND status != 'done'`,
		parentID, stageNo).Scan(&n)
	return n, err
}

// ParentUnfinishedChildren 父任务名下未到终态的子任务数（计划驱动父任务的运行收束闸：
// >0＝阶段链尚在跑，编排器轮次的运行收束不改父任务状态——阶段门/计划工具驱动转移）。
func (s *Store) ParentUnfinishedChildren(parentID string) (int, error) {
	var n int
	err := s.DB.QueryRow(`SELECT COUNT(*) FROM task WHERE parent_id=? AND status NOT IN ('done','cancelled')`,
		parentID).Scan(&n)
	return n, err
}

// TaskRollup 父任务状态上卷结果（124 号 §4.2 末：父任务没有自己的「运行中」——状态由子任务上卷；
// 路线图待确认时 waiting+decision；全部阶段完成转 waiting+deliverable 做整体确认；父任务只能经
// 整体确认进已完成）。
type TaskRollup struct {
	Status      string
	WaitingKind string
	Reason      string
}

// RollupParentStatus 子任务终态后上卷父任务状态（分层机制）。返回 (卷动结果, 是否有变化)。
// 规则（124 号 §4.2 末）：有子任务等你→父等你（reason 标子任务标题）；否则有子任务进行中→父进行中；
// 否则（全部子任务 done）→交由阶段推进逻辑（就绪集调度/整体确认——由调用方 advancePlan 处理），
// 本函数不改。父任务已终态（done/cancelled）不卷。
// REQ-654：调度器刚落实、运行尚未开始的子任务（任务行待开始、没有任何状态记录）按「进行中」上卷——
// 「仍然启动」受阻节点后父任务随即离开「等你」；被用户停止后回到待开始的子任务有状态记录，不计。
func (s *Store) RollupParentStatus(parentID string) (*TaskRollup, bool, error) {
	parent, err := s.GetTask(parentID)
	if err != nil {
		return nil, false, err
	}
	if parent.Status == TaskDone || parent.Status == TaskCancelled {
		return nil, false, nil
	}
	children, err := s.ListTasks(TaskFilter{ParentID: parentID, TopLevel: false})
	if err != nil {
		return nil, false, err
	}
	waiting, inProgress := false, false
	var waitingTitle string
	plan, _ := ParseStagePlan(parent.Plan)
	for _, c := range children {
		switch c.Status {
		case TaskWaiting:
			waiting = true
			waitingTitle = c.Title
		case TaskInProgress:
			inProgress = true
		case TaskTodo:
			// 启动中：计划节点带启动标记且任务行没有任何状态记录（与调度器的并发占用判据同口径）
			if planNodeLaunched(plan, c.ID) {
				if has, err := s.HasTaskStatusLog(c.ID); err == nil && !has {
					inProgress = true
				}
			}
		}
	}
	var r TaskRollup
	switch {
	case waiting:
		r = TaskRollup{Status: TaskWaiting, WaitingKind: WaitQuestion, Reason: "子任务等你：" + waitingTitle}
	case inProgress:
		r = TaskRollup{Status: TaskInProgress, Reason: "子任务进行中"}
	default:
		return nil, false, nil // 全部子任务 done——阶段推进由调用方处理
	}
	if parent.Status == r.Status && parent.WaitingKind == r.WaitingKind {
		return &r, false, nil
	}
	if _, applied, err := s.CommitTaskTransition(parent, r.Status, r.WaitingKind, r.Reason, ActorSystem, ""); err != nil {
		return nil, false, err
	} else if !applied {
		return &r, false, nil
	}
	return &r, true, nil
}

// planNodeLaunched 计划里对应任务行的节点是否带启动标记（调度器落实或「仍然启动」所建；nil 计划=false）。
func planNodeLaunched(plan *StagePlan, taskID string) bool {
	if plan == nil || taskID == "" {
		return false
	}
	for i := range plan.Stages {
		for j := range plan.Stages[i].Subtasks {
			if sub := &plan.Stages[i].Subtasks[j]; sub.TaskID == taskID {
				return sub.Launched
			}
		}
	}
	return false
}

// PlanStageDone 阶段是否完成（阶段内子任务全部 done；无子任务的空阶段视为未落实）。
func (s *Store) PlanStageDone(parentID string, stageNo int) (bool, error) {
	subs, err := s.StageSubtasks(parentID, stageNo)
	if err != nil {
		return false, err
	}
	if len(subs) == 0 {
		return false, nil
	}
	n, err := s.StageIncompleteCount(parentID, stageNo)
	if err != nil {
		return false, err
	}
	return n == 0, nil
}

// ---- 计划节点状态视图（REQ-654-e9bf：阶段视图数据面与调度器的共同依据）----

// 节点状态（PlanNodeView.State）——由计划节点与任务行推出，不落库。
const (
	NodePending   = "pending" // 未落实：计划里有节点、还没有任务行
	NodeBlocked   = "blocked" // 受阻：显式依赖已取消/被跳过/已删除——不自动启动，等人处理
	NodeTodo      = "todo"    // 以下四个=已落实节点沿任务行状态
	NodeProgress  = "in_progress"
	NodeWaiting   = "waiting"
	NodeDone      = "done"
	NodeCancelled = "cancelled"
	NodeSkipped   = "skipped" // 受阻节点被用户跳过
)

// PlanNodeView 计划节点状态视图：落实情况、依赖完成情况、生效上游、受阻与等待原因。
type PlanNodeView struct {
	ID        string        `json:"id"`
	StageNo   int           `json:"stage_no"`
	Index     int           `json:"index"` // 阶段内序（0 起）
	Title     string        `json:"title"`
	DependsOn []string      `json:"depends_on,omitempty"`
	TaskID    string        `json:"task_id,omitempty"`
	Launched  bool          `json:"launched,omitempty"` // 调度器已启动过（之后是否再启动由用户决定）
	State     string        `json:"state"`
	Ready     bool          `json:"ready"`                    // 未落实节点此刻是否就绪（调度器会自动落实）
	Blocked   string        `json:"blocked_reason,omitempty"` // 受阻原因（人话）
	Waiting   string        `json:"waiting_reason,omitempty"` // 未就绪原因（人话）
	Skipped   bool          `json:"skipped,omitempty"`
	Deps      []PlanNodeDep `json:"deps,omitempty"`     // 显式依赖的完成情况
	Upstream  []string      `json:"upstream,omitempty"` // 生效上游节点（显式依赖；没写依赖=上一阶段全部节点）
	Task      *Task         `json:"task,omitempty"`     // 已落实节点的任务行
}

// PlanNodeDep 一个显式依赖的完成情况。
type PlanNodeDep struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	State string `json:"state"`
	Done  bool   `json:"done"`
}

// NodeSettled 节点是否已了结（done/cancelled/skipped）——隐式屏障与整体确认的判据。
func (v *PlanNodeView) NodeSettled() bool {
	switch v.State {
	case NodeDone, NodeCancelled, NodeSkipped:
		return true
	}
	return false
}

// BuildPlanNodeViews 由计划与父任务名下的任务行推出全部节点的状态视图（纯函数）。
//
// 存量计划（落实时不回写任务 id）：某阶段已有任务行且该阶段节点都没有 task_id 时，按位置把任务行
// 对应到节点——这些节点视为已启动过；节点多于任务行时多出的节点视同已取消（任务行被用户删除），
// 调度器不会把它们重新落实。任务行多于节点时补成游离节点，保证阶段视图不丢行。
//
// 就绪规则（场景方案 §5.1）：写了依赖的节点——声明的依赖全部 done 才就绪（可跨阶段提前开始）；
// 没写依赖的节点——第一阶段即就绪，其余阶段等上一阶段全部了结（done/cancelled/skipped）。显式依赖
// 遇到上游已取消/被跳过/已删除＝受阻，不自动启动，交人处理。
func BuildPlanNodeViews(plan *StagePlan, children []*Task) []PlanNodeView {
	if plan == nil || !plan.Split {
		return nil
	}
	byID := make(map[string]*Task, len(children))
	byStage := map[int][]*Task{}
	for _, c := range children {
		byID[c.ID] = c
		byStage[c.StageNo] = append(byStage[c.StageNo], c)
	}
	// 各阶段节点生效标识（上一阶段的隐式上游要引用）
	stageIDs := make([][]string, len(plan.Stages))
	usedRow := map[string]bool{}
	views := []PlanNodeView{}
	for i, st := range plan.Stages {
		rows := byStage[i+1]
		legacy := len(rows) > 0
		for j := range st.Subtasks {
			if st.Subtasks[j].TaskID != "" {
				legacy = false
				break
			}
		}
		for j := range st.Subtasks {
			sub := st.Subtasks[j]
			id := PlanNodeID(i, j, sub)
			stageIDs[i] = append(stageIDs[i], id)
			v := PlanNodeView{ID: id, StageNo: i + 1, Index: j, Title: sub.Title, DependsOn: cleanDeps(sub.DependsOn), Skipped: sub.Skipped}
			var row *Task
			switch {
			case sub.TaskID != "":
				v.TaskID = sub.TaskID
				v.Launched = sub.Launched
				row = byID[sub.TaskID]
			case legacy && j < len(rows):
				v.TaskID = rows[j].ID
				v.Launched = true
				row = rows[j]
			}
			if row != nil {
				usedRow[row.ID] = true
				v.Task = row
				v.State = row.Status
			} else {
				switch {
				case sub.Skipped:
					v.State = NodeSkipped
				case v.TaskID != "": // 任务行已被删除
					v.State = NodeCancelled
				case legacy: // 存量阶段里对不上任务行的节点
					v.State = NodeCancelled
				default:
					v.State = NodePending
				}
			}
			if len(v.DependsOn) == 0 && i > 0 {
				v.Upstream = append([]string{}, stageIDs[i-1]...)
			} else {
				v.Upstream = v.DependsOn
			}
			views = append(views, v)
		}
	}
	// 没有对应上节点的任务行（手工建的子任务、任务行多于节点、阶段号超出计划）→ 游离节点，
	// 保证阶段视图不丢行
	stageNos := make([]int, 0, len(byStage))
	for n := range byStage {
		stageNos = append(stageNos, n)
	}
	sort.Ints(stageNos)
	for _, n := range stageNos {
		k := 0
		for _, r := range byStage[n] {
			if usedRow[r.ID] {
				continue
			}
			views = append(views, PlanNodeView{ID: "row:" + r.ID, StageNo: n, Index: k, Title: r.Title,
				TaskID: r.ID, Launched: true, State: r.Status, Task: r})
			k++
		}
	}
	byNode := make(map[string]*PlanNodeView, len(views))
	for i := range views {
		byNode[views[i].ID] = &views[i]
	}
	for i := range views {
		v := &views[i]
		if len(v.DependsOn) > 0 {
			// 显式依赖的完成情况：落实与否都给（子任务卡与阶段视图要显示依赖状态）；受阻只对未落实
			// 节点成立（已落实的节点沿任务行走，不受上游后续变化影响）
			ready, blocked := true, ""
			for _, d := range v.DependsOn {
				dep := byNode[d]
				dv := PlanNodeDep{ID: d, Done: dep != nil && dep.State == NodeDone}
				if dep != nil {
					dv.Title, dv.State = dep.Title, dep.State
					switch dep.State {
					case NodeCancelled:
						blocked = "依赖「" + dep.Title + "」已取消"
					case NodeSkipped:
						blocked = "依赖「" + dep.Title + "」已跳过"
					}
				} else { // 校验保证不发生；防御：引用不在计划内
					dv.State = NodeCancelled
					blocked = "依赖 " + d + " 不在计划内"
				}
				v.Deps = append(v.Deps, dv)
				if !dv.Done {
					ready = false
				}
			}
			if v.State != NodePending {
				continue
			}
			v.Blocked = blocked
			if v.Blocked == "" {
				v.Ready = ready
				if !ready {
					v.Waiting = "等待依赖完成：" + joinNodeTitles(v.Deps, func(d PlanNodeDep) bool { return !d.Done })
				}
			} else {
				v.State = NodeBlocked
			}
			continue
		}
		if v.State != NodePending {
			continue
		}
		if v.StageNo == 1 {
			v.Ready = true
			continue
		}
		total, settled := 0, 0
		for _, uid := range v.Upstream {
			u := byNode[uid]
			if u == nil {
				continue
			}
			total++
			if u.NodeSettled() {
				settled++
			}
		}
		v.Ready = settled == total
		if !v.Ready {
			v.Waiting = fmt.Sprintf("等上一阶段全部完成（%d/%d）", settled, total)
		}
	}
	return views
}

// cleanDeps 依赖标识清洗（去空白、去空项、去重，保持原序）。
func cleanDeps(deps []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, d := range deps {
		d = strings.TrimSpace(d)
		if d == "" || seen[d] {
			continue
		}
		seen[d] = true
		out = append(out, d)
	}
	return out
}

func joinNodeTitles(deps []PlanNodeDep, keep func(PlanNodeDep) bool) string {
	var parts []string
	for _, d := range deps {
		if keep(d) {
			parts = append(parts, "「"+d.Title+"」（"+nodeStateLabel(d.State)+"）")
		}
	}
	if len(parts) == 0 {
		return "—"
	}
	return strings.Join(parts, "、")
}

// nodeStateLabel 节点状态的中文标签（等待/受阻原因里用）。
func nodeStateLabel(state string) string {
	switch state {
	case NodePending:
		return "未落实"
	case NodeBlocked:
		return "受阻"
	case NodeTodo:
		return "待开始"
	case NodeProgress:
		return "进行中"
	case NodeWaiting:
		return "等你"
	case NodeDone:
		return "已完成"
	case NodeCancelled:
		return "已取消"
	case NodeSkipped:
		return "已跳过"
	}
	return state
}

// TaskPlanNode 子任务在其父计划里的节点视图，连同该计划的全部节点视图。非子任务、或父任务没有拆分
// 计划时返回 (nil, nil, nil)。 REQ-655 的简报注入与上下文回执据此取生效上游。
func (s *Store) TaskPlanNode(task *Task) (*PlanNodeView, []PlanNodeView, error) {
	if task == nil || task.ParentID == "" {
		return nil, nil, nil
	}
	parent, err := s.GetTask(task.ParentID)
	if err != nil {
		if err == ErrNotFound {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	plan, err := ParseStagePlan(parent.Plan)
	if err != nil || plan == nil || !plan.Split {
		return nil, nil, err
	}
	children, err := s.ListTasks(TaskFilter{ParentID: parent.ID, TopLevel: false})
	if err != nil {
		return nil, nil, err
	}
	all := BuildPlanNodeViews(plan, children)
	for i := range all {
		if all[i].TaskID == task.ID {
			return &all[i], all, nil
		}
	}
	return nil, all, nil
}

// 上游交付注入上限（场景方案 §5.2：指针不是全文——单条摘要与总量都设上限，全文由文件工具读）。
const (
	UpstreamSummaryCap  = 600  // 单条交付摘要字符上限
	UpstreamTotalCap    = 4000 // 全部上游摘要合计字符上限
	UpstreamArtifactCap = 5    // 单个上游列出的产物数上限
)

// UpstreamArtifact 上游交付里的一个产物（名称与路径）。
type UpstreamArtifact struct {
	Name string `json:"name"`
	Path string `json:"path,omitempty"`
}

// UpstreamItem 生效上游里一个已完成节点的交付摘要（REQ-655-8c1b：注入子任务简报；只给指针）。
type UpstreamItem struct {
	NodeID    string             `json:"node_id"`
	TaskID    string             `json:"task_id"`
	Title     string             `json:"title"`
	Summary   string             `json:"summary"`
	Artifacts []UpstreamArtifact `json:"artifacts"`
}

// UpstreamDeliverables 节点生效上游里已完成节点的交付摘要（纯函数；node=nil 返回 nil）。只收已完成
// 的上游；没有交付卡的（模型未申报）如实只给标题。按单条与总量上限截断。
func UpstreamDeliverables(all []PlanNodeView, node *PlanNodeView) []UpstreamItem {
	if node == nil || len(node.Upstream) == 0 {
		return nil
	}
	byID := make(map[string]*PlanNodeView, len(all))
	for i := range all {
		byID[all[i].ID] = &all[i]
	}
	var out []UpstreamItem
	used := 0
	for _, uid := range node.Upstream {
		u := byID[uid]
		if u == nil || u.State != NodeDone || u.Task == nil {
			continue
		}
		item := UpstreamItem{NodeID: u.ID, TaskID: u.TaskID, Title: u.Title}
		var d struct {
			Summary   string `json:"summary"`
			Artifacts []struct {
				Name string `json:"name"`
				Path string `json:"path"`
			} `json:"artifacts"`
		}
		if len(u.Task.Deliverable) > 0 {
			_ = json.Unmarshal(u.Task.Deliverable, &d)
		}
		item.Summary = truncateRunes(strings.TrimSpace(d.Summary), UpstreamSummaryCap)
		budget := UpstreamTotalCap - used
		if budget <= 0 {
			break
		}
		if runeLen(item.Summary) > budget {
			item.Summary = truncateRunes(item.Summary, budget)
		}
		used += runeLen(item.Summary)
		for _, a := range d.Artifacts {
			if len(item.Artifacts) >= UpstreamArtifactCap {
				break
			}
			if strings.TrimSpace(a.Name) == "" && strings.TrimSpace(a.Path) == "" {
				continue
			}
			item.Artifacts = append(item.Artifacts, UpstreamArtifact{Name: a.Name, Path: a.Path})
		}
		out = append(out, item)
	}
	return out
}

func runeLen(s string) int { return len([]rune(s)) }

func truncateRunes(s string, limit int) string {
	if limit <= 0 || runeLen(s) <= limit {
		return s
	}
	r := []rune(s)
	return string(r[:limit]) + "…"
}
