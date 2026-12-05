package store

// REQ-642-c3b2/M450-c3b2 分层任务通用机制（124 号 §4.8）：「计划」这一个结构——路线图＝全程
// 阶段名与门；subtasks 只在轮到该阶段时填实。机制校验四条：阶段 ≤8、单阶段已落实子任务 ≤8、
// 每个子任务 goal 与 acceptance 非空、gate ∈ {confirm, auto}。场景知识不进代码（工作流技能
// 是 T8 的普通技能）。

import (
	"encoding/json"
	"fmt"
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

// StageSubtask 计划中的子任务描述（轮到该阶段时由服务端落实为 task 行）。
type StageSubtask struct {
	Title        string   `json:"title"`
	Kind         string   `json:"kind,omitempty"`
	AssigneeType string   `json:"assignee_type,omitempty"` // 空=agent
	AssigneeID   string   `json:"assignee_id,omitempty"`
	Goal         string   `json:"goal"`
	Acceptance   []string `json:"acceptance"`
	Parallel     bool     `json:"parallel,omitempty"`
}

// StageGate 阶段（路线图行）：名称＋门＋（轮到时填实的）子任务清单。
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

// ValidatePlan 机制校验四条（124 号 §4.8）：阶段 ≤8、单阶段已落实子任务 ≤8、每个子任务 goal
// 与 acceptance 非空、gate ∈ {confirm, auto}。split=false 仅校验 stages 为空。不合规返回人话错误
// （编排器工具据此退回重出一次；仍不合规降级为不拆分并在时间线标注——降级动作在调用方）。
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
			if sub.AssigneeType == AssigneeProject && StringBlank(sub.AssigneeID) {
				return fmt.Errorf("阶段 %d 子任务 %d 指派团队缺 project id", i+1, j+1)
			}
		}
		if len(st.Subtasks) > PlanSubtaskCap {
			return fmt.Errorf("阶段 %d 子任务数 %d 超上限 %d", i+1, len(st.Subtasks), PlanSubtaskCap)
		}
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

// PlanStage 落实进度（路线图确认后随子任务创建推进）：stage_no 从 1 起。
const planFirstStage = 1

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

// CreateSubtask 落实一个阶段子任务（服务端按计划创建，124 号 §4.8「确认后由服务端按计划直接
// 落实第一阶段子任务并启动（不再经模型）」）：parent_id/stage_no/kind 落列；work_dir 空=继承父任务
// （设计文档与代码落在同一处）；confirm_mode 按阶段门（auto 门=子任务跑完即 done）。状态恒 todo，
// 启动随调用方。
func (s *Store) CreateSubtask(parent *Task, stageNo int, sub StageSubtask) (*Task, error) {
	acceptance := sub.Acceptance
	if acceptance == nil {
		acceptance = []string{}
	}
	acc, _ := json.Marshal(acceptance)
	workDir := parent.WorkDir // 子任务未填工作目录时继承父任务（124 号 §4.8）
	t := &Task{
		EngineeringID: parent.EngineeringID,
		Title:         sub.Title,
		Description:   sub.Goal,
		Acceptance:    acceptance,
		Status:        TaskTodo,
		AssigneeType:  AssigneeAgent,
		AssigneeID:    parent.AssigneeID,
		ConfirmMode:   ConfirmManual,
		WorkDir:       workDir,
		ParentID:      parent.ID,
		StageNo:       stageNo,
	}
	if sub.AssigneeType == AssigneeProject && sub.AssigneeID != "" {
		t.AssigneeType = AssigneeProject
		t.AssigneeID = sub.AssigneeID
	} else if sub.AssigneeID != "" {
		t.AssigneeID = sub.AssigneeID
	}
	if sub.Kind != "" {
		t.Kind = sub.Kind
	}
	ts := now()
	t.ID = NewID()
	if _, err := s.DB.Exec(`INSERT INTO task (`+taskInsertCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		t.ID, t.EngineeringID, t.Title, t.Description, string(acc), t.Status, t.WaitingKind, t.AssigneeType, t.AssigneeID,
		t.ConfirmMode, t.WorkDir, t.ConversationID, rawJSON(t.Deliverable), t.WakeCount, engBindVal(&t.ParentID), t.StageNo,
		t.Kind, rawJSON(t.Plan), t.Position, ts, ts, t.DoneAt, t.CancelledAt, ""); err != nil {
		return nil, err
	}
	return s.GetTask(t.ID)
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
// 否则（全部子任务 done）→交由阶段推进逻辑（阶段门/末阶段整体确认——由调用方编排器唤醒链处理），
// 本函数不改。父任务已终态（done/cancelled）不卷。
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
	for _, c := range children {
		switch c.Status {
		case TaskWaiting:
			waiting = true
			waitingTitle = c.Title
		case TaskInProgress:
			inProgress = true
		}
	}
	var r TaskRollup
	switch {
	case waiting:
		r = TaskRollup{Status: TaskWaiting, WaitingKind: WaitQuestion, Reason: "子任务等你：" + waitingTitle}
	case inProgress:
		r = TaskRollup{Status: TaskInProgress, Reason: "子任务进行中"}
	default:
		return nil, false, nil // 全部子任务 done——阶段推进由编排器唤醒链处理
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

// FulfilPlanStage 按计划落实一个阶段的子任务（124 号 §4.8「确认后由服务端按计划直接落实，
// 不再经模型」）：逐子任务建 task 行（auto 门=子任务 confirm_mode=auto）；work_dir 空=继承父任务。
// 同时把父任务 stage_no 推进到该阶段（编排器简报读它定位当前阶段）。返回建好的子任务行。
func (s *Store) FulfilPlanStage(parent *Task, stageNo int, subs []StageSubtask, gate string) ([]*Task, error) {
	created := make([]*Task, 0, len(subs))
	for i, sub := range subs {
		acceptance := sub.Acceptance
		if acceptance == nil {
			acceptance = []string{}
		}
		acc, _ := json.Marshal(acceptance)
		assigneeType, assigneeID := AssigneeAgent, parent.AssigneeID
		if sub.AssigneeType == AssigneeProject && sub.AssigneeID != "" {
			assigneeType, assigneeID = AssigneeProject, sub.AssigneeID
		} else if sub.AssigneeID != "" {
			assigneeID = sub.AssigneeID
		}
		confirmMode := ConfirmManual
		if gate == GateAuto {
			confirmMode = ConfirmAuto
		}
		ts := now()
		id := NewID()
		if _, err := s.DB.Exec(`INSERT INTO task (`+taskInsertCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			id, parent.EngineeringID, sub.Title, sub.Goal, string(acc), TaskTodo, "", assigneeType, assigneeID,
			confirmMode, parent.WorkDir, "", "", 0, engBindVal(&parent.ID), stageNo,
			sub.Kind, "", float64(i), ts, ts, "", "", ""); err != nil {
			return created, err
		}
		t, err := s.GetTask(id)
		if err != nil {
			return created, err
		}
		created = append(created, t)
	}
	if _, err := s.DB.Exec(`UPDATE task SET stage_no=? WHERE id=?`, stageNo, parent.ID); err != nil {
		return created, err
	}
	return created, nil
}

// AdvancePlanStage 父任务 stage_no 推进到下一阶段（编排器落实下一阶段前调用）。
// 无下一阶段返回 false。
func (s *Store) AdvancePlanStage(parentID string, plan *StagePlan) bool {
	parent, err := s.GetTask(parentID)
	if err != nil {
		return false
	}
	next := parent.StageNo + 1
	if plan == nil || next > len(plan.Stages) {
		return false
	}
	_, err = s.DB.Exec(`UPDATE task SET stage_no=? WHERE id=?`, next, parentID)
	return err == nil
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
