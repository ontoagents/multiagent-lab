package store

// REQ-636-0ed0/M444-0ed0 任务实体存储与状态机（124 号 §4.1/§4.2；01 §3.34）。
// 任务=「一件事」的独立实体：跨多次运行、承载验收标准/负责人/交付；会话只是运行载体
// （conversation.task_id 反向指针，绑定随 REQ-637 接线）。状态只经转移表改写——NextStatus 是纯函数
// （全分支单测），ApplyTaskEvent 是唯一写路径并落 task_status_log；禁止手改状态与拖拽。

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

// 任务状态（与迁移 095 CHECK 约束同值）。
const (
	TaskTodo       = "todo"        // 待开始：已建未启动，或运行被停止/暂停后可重新启动
	TaskInProgress = "in_progress" // 进行中：有运行在跑（含后台委派未结束）
	TaskWaiting    = "waiting"     // 等你：需要用户介入，WaitingKind 细分
	TaskDone       = "done"        // 已完成：用户确认交付（confirm_mode=auto 的任务运行完成后自动进入）
	TaskCancelled  = "cancelled"   // 已取消：不再做
)

// 「等你」五子类（waiting_kind；非等待态恒空串）。
const (
	WaitQuestion    = "question"    // 等回答
	WaitApproval    = "approval"    // 等审批
	WaitDecision    = "decision"    // 等裁决（REQ-553 分歧裁决；T7 起也用于「待确认计划」）
	WaitDeliverable = "deliverable" // 待确认交付
	WaitFailed      = "failed"      // 运行失败
)

// 负责人类型：智能体／团队（项目）。
const (
	AssigneeAgent   = "agent"
	AssigneeProject = "project"
)

// 确认模式：manual=交付须经用户确认；auto=运行完成即已完成的任务（「问一句」免确认）。
const (
	ConfirmManual = "manual"
	ConfirmAuto   = "auto"
)

// Task 任务（一件事）。ParentID/StageNo/Kind 与 Plan 为分层任务预留列——T1 随表建好、T7 才启用语义，
// T1~T6 期间恒为默认值。
type Task struct {
	ID             string          `json:"id"`
	EngineeringID  string          `json:"engineering_id"`
	Title          string          `json:"title"`
	Description    string          `json:"description"`
	Acceptance     []string        `json:"acceptance"` // 验收标准
	Status         string          `json:"status"`
	WaitingKind    string          `json:"waiting_kind"`
	AssigneeType   string          `json:"assignee_type"`
	AssigneeID     string          `json:"assignee_id"`
	ConfirmMode    string          `json:"confirm_mode"`
	WorkDir        string          `json:"work_dir"`        // 任务工作目录（空=用智能体默认目录；注入随 REQ-637）
	ConversationID string          `json:"conversation_id"` // 绑定的执行会话（首次启动时创建，之后复用）
	Deliverable    json.RawMessage `json:"deliverable,omitempty"`
	WakeCount      int             `json:"wake_count"` // 自动回喂次数（护栏，默认上限 5）
	ParentID       string          `json:"parent_id,omitempty"`
	StageNo        int             `json:"stage_no"`
	Kind           string          `json:"kind,omitempty"`
	Plan           json.RawMessage `json:"plan,omitempty"`
	SkillID        string          `json:"skill_id,omitempty"` // REQ-643 T8：任务级手动指定的工作流技能（空=编排器自行匹配）
	Position       float64         `json:"position"`
	CreatedAt      string          `json:"created_at"`
	UpdatedAt      string          `json:"updated_at"`
	DoneAt         string          `json:"done_at,omitempty"`
	CancelledAt    string          `json:"cancelled_at,omitempty"`
}

// TaskComment 任务评论（时间线「评论」条目）。
type TaskComment struct {
	ID        string `json:"id"`
	TaskID    string `json:"task_id"`
	Content   string `json:"content"`
	RunID     string `json:"run_id,omitempty"` // 该评论触发的那次运行（未触发=空）
	CreatedAt string `json:"created_at"`
}

// TaskStatusLog 任务状态记录（时间线「状态记录」条目；每次转移落一行）。
type TaskStatusLog struct {
	ID          string `json:"id"`
	TaskID      string `json:"task_id"`
	FromStatus  string `json:"from_status"`
	ToStatus    string `json:"to_status"`
	WaitingKind string `json:"waiting_kind"`
	Reason      string `json:"reason"`
	RunID       string `json:"run_id,omitempty"`
	Actor       string `json:"actor"` // user | system
	CreatedAt   string `json:"created_at"`
}

// taskCols 读取列序（parent_id 归一为空串=顶层）；taskInsertCols 写入列序——同序去掉 COALESCE
// （INSERT 列清单里不能放表达式）。
const taskCols = `id, engineering_id, title, description, acceptance, status, waiting_kind, assignee_type, assignee_id,
 confirm_mode, work_dir, conversation_id, deliverable, wake_count, COALESCE(parent_id,''), stage_no, kind, plan,
 position, created_at, updated_at, done_at, cancelled_at, skill_id`

const taskInsertCols = `id, engineering_id, title, description, acceptance, status, waiting_kind, assignee_type, assignee_id,
 confirm_mode, work_dir, conversation_id, deliverable, wake_count, parent_id, stage_no, kind, plan,
 position, created_at, updated_at, done_at, cancelled_at, skill_id`

func scanTask(row interface{ Scan(...any) error }) (*Task, error) {
	var t Task
	var acceptance string
	var deliverable, plan string
	err := row.Scan(&t.ID, &t.EngineeringID, &t.Title, &t.Description, &acceptance, &t.Status, &t.WaitingKind,
		&t.AssigneeType, &t.AssigneeID, &t.ConfirmMode, &t.WorkDir, &t.ConversationID, &deliverable, &t.WakeCount,
		&t.ParentID, &t.StageNo, &t.Kind, &plan, &t.Position, &t.CreatedAt, &t.UpdatedAt, &t.DoneAt, &t.CancelledAt,
		&t.SkillID)
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(acceptance), &t.Acceptance)
	if t.Acceptance == nil {
		t.Acceptance = []string{}
	}
	if deliverable != "" {
		t.Deliverable = json.RawMessage(deliverable)
	}
	if plan != "" {
		t.Plan = json.RawMessage(plan)
	}
	return &t, nil
}

// rawJSON JSON 列写入值（nil/空=列默认空串）。
func rawJSON(v json.RawMessage) string {
	if len(v) == 0 {
		return ""
	}
	return string(v)
}

// CheckTaskAssignee 负责人取值校验：类型 ∈ agent|project 且对应实体存在（人话优先于 FK 兜底）。
// 计划节点的负责人在路线图确认与编排器工具处同走此校验（REQ-654/656）。
func (s *Store) CheckTaskAssignee(typ, id string) error {
	if id == "" {
		return &HTTPError{Status: 400, Msg: "assignee_id required"}
	}
	switch typ {
	case AssigneeAgent:
		if _, err := s.GetAgent(id); err != nil {
			if errors.Is(err, ErrNotFound) {
				return &HTTPError{Status: 400, Msg: "agent not found"}
			}
			return err
		}
	case AssigneeProject:
		if _, err := s.GetProject(id); err != nil {
			if errors.Is(err, ErrNotFound) {
				return &HTTPError{Status: 400, Msg: "project not found"}
			}
			return err
		}
	default:
		return &HTTPError{Status: 400, Msg: "assignee_type must be agent or project"}
	}
	return nil
}

// CreateTask 新建任务——状态恒为 todo（启动随 REQ-637）；校验工程/负责人/父任务存在性与枚举取值。
// 负责人缺省：类型缺省为智能体；智能体任务未指定负责人时取工程默认智能体（一句话建任务的折叠态）。
func (s *Store) CreateTask(t *Task) (*Task, error) {
	if t.EngineeringID == "" {
		return nil, &HTTPError{Status: 400, Msg: "engineering_id required"}
	}
	eng, err := s.GetEngineering(t.EngineeringID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(t.Title) == "" {
		return nil, &HTTPError{Status: 400, Msg: "title required"}
	}
	if t.AssigneeType == "" {
		t.AssigneeType = AssigneeAgent
	}
	if t.AssigneeType == AssigneeAgent && t.AssigneeID == "" {
		t.AssigneeID = eng.DefaultAgentID
	}
	if t.AssigneeID == "" {
		return nil, &HTTPError{Status: 400, Msg: "assignee_id required (the engineering has no default agent)"}
	}
	// REQ-661-4ae7/M469-4ae7 目录预填（写时复制）：任务未填工作目录、工程设了默认团队、且该团队绑定了
	// 目录——三者同时满足时取团队目录；之后团队改目录不回溯。子任务经计划落实继承父任务目录。
	if strings.TrimSpace(t.WorkDir) == "" {
		t.WorkDir = s.EngineeringDefaultProjectDir(eng)
	}
	if err := s.CheckTaskAssignee(t.AssigneeType, t.AssigneeID); err != nil {
		return nil, err
	}
	if t.ConfirmMode == "" {
		t.ConfirmMode = ConfirmManual
	}
	if t.ConfirmMode != ConfirmManual && t.ConfirmMode != ConfirmAuto {
		return nil, &HTTPError{Status: 400, Msg: "confirm_mode must be manual or auto"}
	}
	if t.ParentID != "" {
		if _, err := s.GetTask(t.ParentID); err != nil {
			if errors.Is(err, ErrNotFound) {
				return nil, &HTTPError{Status: 400, Msg: "parent task not found"}
			}
			return nil, err
		}
	}
	if t.Acceptance == nil {
		t.Acceptance = []string{}
	}
	acc, _ := json.Marshal(t.Acceptance)
	if t.ID == "" {
		t.ID = NewID()
	}
	t.Status, t.WaitingKind, t.ConversationID = TaskTodo, "", ""
	t.DoneAt, t.CancelledAt = "", ""
	ts := now()
	_, err = s.DB.Exec(`INSERT INTO task (`+taskInsertCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		t.ID, t.EngineeringID, t.Title, t.Description, string(acc), t.Status, t.WaitingKind, t.AssigneeType, t.AssigneeID,
		t.ConfirmMode, t.WorkDir, t.ConversationID, rawJSON(t.Deliverable), t.WakeCount, engBindVal(&t.ParentID), t.StageNo,
		t.Kind, rawJSON(t.Plan), t.Position, ts, ts, t.DoneAt, t.CancelledAt, t.SkillID)
	if err != nil {
		return nil, err
	}
	return s.GetTask(t.ID)
}

// TaskFilter 任务列表过滤（看板数据）。TopLevel=只取顶层任务（看板口径，124 号 §6「看板只放顶层任务」）；
// ParentID 非空=取该父任务的子任务（T7 阶段视图）。
type TaskFilter struct {
	EngineeringID string
	Status        string
	Query         string // 标题/描述 包含匹配（大小写不敏感）
	AssigneeID    string
	TopLevel      bool
	ParentID      string
	StageNo       int // REQ-642 T7：≥0=按阶段过滤（与 ParentID 同用）；未设（0 且 ParentID 空）不参与
}

// ListTasks 按过滤条件列出任务（看板序：position, created_at, id）。
func (s *Store) ListTasks(f TaskFilter) ([]*Task, error) {
	q := `SELECT ` + taskCols + ` FROM task WHERE 1=1`
	var args []any
	if f.EngineeringID != "" {
		q += ` AND engineering_id = ?`
		args = append(args, f.EngineeringID)
	}
	if f.Status != "" {
		q += ` AND status = ?`
		args = append(args, f.Status)
	}
	if f.AssigneeID != "" {
		q += ` AND assignee_id = ?`
		args = append(args, f.AssigneeID)
	}
	if f.Query != "" {
		q += ` AND (title LIKE ? ESCAPE '\' OR description LIKE ? ESCAPE '\')`
		like := "%" + escapeLike(f.Query) + "%"
		args = append(args, like, like)
	}
	if f.ParentID != "" {
		q += ` AND parent_id = ?`
		args = append(args, f.ParentID)
		if f.StageNo > 0 { // REQ-642 T7：阶段过滤（与 ParentID 同用）
			q += ` AND stage_no = ?`
			args = append(args, f.StageNo)
		}
	} else if f.TopLevel {
		q += ` AND parent_id IS NULL`
	}
	q += ` ORDER BY position, created_at, id`
	rows, err := s.DB.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// GetTask 按 ID 查询。
func (s *Store) GetTask(id string) (*Task, error) {
	row := s.DB.QueryRow(`SELECT `+taskCols+` FROM task WHERE id = ?`, id)
	t, err := scanTask(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return t, err
}

// UpdateTask 改标题/描述/验收标准/工作目录（全量覆盖）。负责人：两字段皆空=不改；只带 ID=沿用原类型；
// 带不同值则仅 todo 可改——非 todo 任务改负责人即 400（124 号 §5）。状态/绑定会话/交付不经本路径。
func (s *Store) UpdateTask(t *Task) (*Task, error) {
	cur, err := s.GetTask(t.ID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(t.Title) == "" {
		return nil, &HTTPError{Status: 400, Msg: "title required"}
	}
	if t.AssigneeType == "" && t.AssigneeID == "" {
		t.AssigneeType, t.AssigneeID = cur.AssigneeType, cur.AssigneeID
	} else if t.AssigneeType == "" || t.AssigneeID == "" {
		// 只带一半无法判定意图，按未填字段沿用原值
		if t.AssigneeType == "" {
			t.AssigneeType = cur.AssigneeType
		}
		if t.AssigneeID == "" {
			t.AssigneeID = cur.AssigneeID
		}
	}
	if (t.AssigneeType != cur.AssigneeType || t.AssigneeID != cur.AssigneeID) && cur.Status != TaskTodo {
		return nil, &HTTPError{Status: 400, Msg: "assignee can only be changed while the task is todo"}
	}
	if t.AssigneeType != cur.AssigneeType || t.AssigneeID != cur.AssigneeID {
		if err := s.CheckTaskAssignee(t.AssigneeType, t.AssigneeID); err != nil {
			return nil, err
		}
	}
	if t.Acceptance == nil {
		t.Acceptance = []string{}
	}
	acc, _ := json.Marshal(t.Acceptance)
	// skill_id（REQ-643 T8 任务级手动指定工作流技能）：未带值沿用原值；仅 todo 可改（已启动不改编排参照）
	if t.SkillID == "" {
		t.SkillID = cur.SkillID
	} else if cur.Status != TaskTodo {
		return nil, &HTTPError{Status: 400, Msg: "skill can only be changed while the task is todo"}
	}
	res, err := s.DB.Exec(`UPDATE task SET title=?, description=?, acceptance=?, work_dir=?, assignee_type=?, assignee_id=?, skill_id=?, updated_at=? WHERE id=?`,
		t.Title, t.Description, string(acc), t.WorkDir, t.AssigneeType, t.AssigneeID, t.SkillID, now(), t.ID)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return s.GetTask(t.ID)
}

// DeleteTask 删除任务：绑定会话经 conversation.task_id ON DELETE SET NULL 解绑（不删会话）；评论与状态
// 记录级联。进行中/等你的任务须先取消（取消先停活跃运行随 REQ-637）——409。
func (s *Store) DeleteTask(id string) error {
	cur, err := s.GetTask(id)
	if err != nil {
		return err
	}
	if cur.Status == TaskInProgress || cur.Status == TaskWaiting {
		return &HTTPError{Status: http.StatusConflict, Msg: "cancel the task before deleting"}
	}
	res, err := s.DB.Exec(`DELETE FROM task WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// CountUnfinishedTasks 工程名下未完结任务数（todo/in_progress/waiting）——删工程前置校验数据源。
func (s *Store) CountUnfinishedTasks(engineeringID string) (int, error) {
	var n int
	err := s.DB.QueryRow(`SELECT COUNT(*) FROM task WHERE engineering_id = ? AND status IN ('todo','in_progress','waiting')`,
		engineeringID).Scan(&n)
	return n, err
}

// SetTaskDeliverable 落最近一次交付卡（REQ-639-9ff3/M447-9ff3，124 号 §4.4：单槽=最近一次，
// 看板/时间线免扫事件）。只写 deliverable 列（状态机列不动）。
func (s *Store) SetTaskDeliverable(taskID string, d any) error {
	b, err := json.Marshal(d)
	if err != nil {
		return err
	}
	res, err := s.DB.Exec(`UPDATE task SET deliverable=? WHERE id=?`, string(b), taskID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// IncrementTaskWakeCount 自动回喂计数 +1（REQ-640-e9c6/M448-e9c6 护栏），返回新计数。
func (s *Store) IncrementTaskWakeCount(taskID string) (int, error) {
	res, err := s.DB.Exec(`UPDATE task SET wake_count=wake_count+1 WHERE id=?`, taskID)
	if err != nil {
		return 0, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return 0, ErrNotFound
	}
	var n int
	err = s.DB.QueryRow(`SELECT wake_count FROM task WHERE id=?`, taskID).Scan(&n)
	return n, err
}

// BindTaskConversation 绑定任务执行会话（REQ-637-6740/M445-6740，124 号 §4.3 D2：任务与执行会话一对一，
// 之后的运行——打回、追问、自动回喂——全部复用它）。反向指针 conversation.task_id（运行联动与列表
// 过滤的依据）与 task.conversation_id 同事务写入。仅首次绑定生效：任务已有绑定会话则不改
// bound=false（并发「启动」各自建会话时后者落空，由调用方收尾），返回最新任务。
func (s *Store) BindTaskConversation(taskID, convID string) (t *Task, bound bool, err error) {
	cur, err := s.GetTask(taskID)
	if err != nil {
		return nil, false, err
	}
	if cur.ConversationID != "" {
		return cur, false, nil
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return nil, false, err
	}
	// 条件更新：并发启动以「先绑上者为准」
	res, err := tx.Exec(`UPDATE task SET conversation_id=?, updated_at=? WHERE id=? AND conversation_id=''`, convID, now(), taskID)
	if err != nil {
		tx.Rollback()
		return nil, false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		tx.Rollback()
		latest, gerr := s.GetTask(taskID)
		return latest, false, gerr
	}
	cres, err := tx.Exec(`UPDATE conversation SET task_id=? WHERE id=?`, taskID, convID)
	if err != nil {
		tx.Rollback()
		return nil, false, err
	}
	if n, _ := cres.RowsAffected(); n == 0 { // 会话不存在：不留悬空的 conversation_id
		tx.Rollback()
		return nil, false, ErrNotFound
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	updated, err := s.GetTask(taskID)
	return updated, true, err
}

// CreateTaskComment 添加评论并落评论行。runID=该评论触发的那次运行（未触发=空）。
func (s *Store) CreateTaskComment(taskID, content, runID string) (*TaskComment, error) {
	if strings.TrimSpace(content) == "" {
		return nil, &HTTPError{Status: 400, Msg: "content required"}
	}
	if _, err := s.GetTask(taskID); err != nil {
		return nil, err
	}
	id := NewID()
	if _, err := s.DB.Exec(`INSERT INTO task_comment (id, task_id, content, run_id, created_at) VALUES (?,?,?,?,?)`,
		id, taskID, content, runID, now()); err != nil {
		return nil, err
	}
	var c TaskComment
	err := s.DB.QueryRow(`SELECT id, task_id, content, run_id, created_at FROM task_comment WHERE id = ?`, id).
		Scan(&c.ID, &c.TaskID, &c.Content, &c.RunID, &c.CreatedAt)
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// ListTaskComments 任务评论（时间正序）。
func (s *Store) ListTaskComments(taskID string) ([]*TaskComment, error) {
	rows, err := s.DB.Query(`SELECT id, task_id, content, run_id, created_at FROM task_comment WHERE task_id = ? ORDER BY created_at, id`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*TaskComment
	for rows.Next() {
		var c TaskComment
		if err := rows.Scan(&c.ID, &c.TaskID, &c.Content, &c.RunID, &c.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, &c)
	}
	return out, rows.Err()
}

// ListTaskStatusLogs 任务状态记录（时间正序）。
func (s *Store) ListTaskStatusLogs(taskID string) ([]*TaskStatusLog, error) {
	rows, err := s.DB.Query(`SELECT id, task_id, from_status, to_status, waiting_kind, reason, run_id, actor, created_at
 FROM task_status_log WHERE task_id = ? ORDER BY created_at, id`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*TaskStatusLog
	for rows.Next() {
		var l TaskStatusLog
		if err := rows.Scan(&l.ID, &l.TaskID, &l.FromStatus, &l.ToStatus, &l.WaitingKind, &l.Reason, &l.RunID, &l.Actor, &l.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, &l)
	}
	return out, rows.Err()
}

// ---- 状态机（124 号 §4.2 转移表）----

// 运行终态原因词表（与 chat 包 runFinalize 的 run.finished reason／run.error 同值）。
const (
	RunCompleted     = "completed"
	RunInterrupted   = "interrupted" // 挂起等待人工（interrupt_state 已落库）
	RunStopped       = "stopped"
	RunPaused        = "paused"
	RunVerifyFailed  = "verify_failed"
	RunMaxIterations = "max_iterations"
	RunError         = "error"
)

// TaskEventKind 状态机输入事件种类。
type TaskEventKind string

const (
	EvStart          TaskEventKind = "start"           // 用户启动（建即跑／点「启动」）→ 发起运行
	EvRunStarted     TaskEventKind = "run_started"     // 绑定会话 run.started（幂等）
	EvSuspended      TaskEventKind = "suspended"       // 运行中挂起（等待子类见 TaskEvent.Wait）
	EvRunFinished    TaskEventKind = "run_finished"    // 绑定会话运行终态（原因见 TaskEvent.Reason）
	EvWakeLimit      TaskEventKind = "wake_limit"      // 自动回喂次数达上限
	EvUserConfirm    TaskEventKind = "confirm"         // 用户确认完成（仅 waiting+deliverable）
	EvUserReject     TaskEventKind = "reject"          // 用户打回或追加要求 → 发起新运行
	EvUserCancel     TaskEventKind = "cancel"          // 用户取消（调用方先停活跃运行）
	EvCommentTrigger TaskEventKind = "comment_trigger" // 评论并触发（无活跃运行）
)

// TaskEvent 一次状态机输入。Reason=EvRunFinished 的终态原因；Wait=挂起的等待子类（EvSuspended 必带，
// RunInterrupted 缺省按 question）；DelegatesRunning=completed 时该会话是否仍有运行中的后台委派
// （有则保持进行中，等协调者自动回喂）。
type TaskEvent struct {
	Kind             TaskEventKind
	Reason           string
	Wait             string
	DelegatesRunning bool
}

// 发起一次新运行的三类用户动作 → 写入状态记录的原因。
var startReason = map[TaskEventKind]string{EvStart: "started", EvCommentTrigger: "comment", EvUserReject: "rejected"}

// NextStatus 任务状态转移表（纯函数）：cur/curWait=任务当前状态与等待子类；返回转移后的状态、等待子类
// 与写入状态记录的原因。ok=false 表示该事件在当前状态下不构成转移（done/cancelled 吸收、重复事件、
// 无变化）——此时返回值恒为当前状态原样（cur, curWait, ""），调用方不落状态记录。
func NextStatus(cur, curWait, confirmMode string, ev TaskEvent) (next, kind, reason string, ok bool) {
	next, kind, reason = taskTransition(cur, curWait, confirmMode, ev)
	if next == cur && kind == curWait {
		return cur, curWait, "", false
	}
	return next, kind, reason, true
}

// taskTransition 转移表逐行（124 号 §4.2）；不构成转移时返回当前状态。open=未完结三态
// （todo/in_progress/waiting），done/cancelled 为吸收态——只有取消能离开。
func taskTransition(cur, curWait, confirmMode string, ev TaskEvent) (next, kind, reason string) {
	open := cur == TaskTodo || cur == TaskInProgress || cur == TaskWaiting
	switch ev.Kind {
	case EvUserCancel:
		if cur == TaskCancelled {
			return cur, "", ""
		}
		return TaskCancelled, "", "cancelled"
	case EvStart, EvCommentTrigger, EvUserReject:
		if !open || cur == TaskInProgress {
			return cur, curWait, ""
		}
		return TaskInProgress, "", startReason[ev.Kind]
	case EvRunStarted:
		if !open {
			return cur, curWait, ""
		}
		// 幂等：已是进行中则状态不变（答复后恢复／打回后再跑都落这里）
		return TaskInProgress, "", "run_started"
	case EvSuspended:
		if !open {
			return cur, curWait, ""
		}
		return TaskWaiting, waitKindOf(ev.Wait), "suspended"
	case EvWakeLimit:
		if !open {
			return cur, curWait, ""
		}
		return TaskWaiting, WaitFailed, "wake_limit"
	case EvUserConfirm:
		if cur != TaskWaiting || curWait != WaitDeliverable {
			return cur, curWait, ""
		}
		return TaskDone, "", "confirmed"
	case EvRunFinished:
		if !open {
			return cur, curWait, ""
		}
		switch ev.Reason {
		case RunCompleted:
			if ev.DelegatesRunning {
				return cur, curWait, "" // 等后台委派全部结束后协调者自动回喂（§4.6）
			}
			if confirmMode == ConfirmAuto {
				return TaskDone, "", RunCompleted
			}
			return TaskWaiting, WaitDeliverable, RunCompleted
		case RunVerifyFailed, RunMaxIterations:
			return TaskWaiting, WaitDeliverable, ev.Reason
		case RunInterrupted:
			return TaskWaiting, waitKindOf(ev.Wait), RunInterrupted
		case RunError:
			return TaskWaiting, WaitFailed, RunError
		case RunStopped, RunPaused:
			return TaskTodo, "", ev.Reason
		}
	}
	return cur, curWait, ""
}

// waitKindOf 等待子类归一：取值非法/缺省回落 question（挂起缺省是等回答）。
func waitKindOf(w string) string {
	switch w {
	case WaitApproval, WaitDecision:
		return w
	}
	return WaitQuestion
}

// WaitKindOfRunInterrupt 运行挂起子类（chat 包 interruptState.Kind：ask_human / approval / conflict）
// → 任务等待子类。REQ-637-6740/M445-6740：run.finished(interrupted) 的细分依据。
func WaitKindOfRunInterrupt(kind string) string {
	switch kind {
	case "approval":
		return WaitApproval
	case "conflict":
		return WaitDecision
	}
	return WaitQuestion
}

// 状态记录的行为者。
const (
	ActorUser   = "user"
	ActorSystem = "system"
)

// ApplyTaskEvent 按转移表推进任务状态并落状态记录——任务状态唯一写路径。applied=false=事件未构成转移
// （或状态已被并发事件改走，返回当前最新任务）。转移与状态记录同事务提交。
func (s *Store) ApplyTaskEvent(taskID string, ev TaskEvent, actor, runID string) (t *Task, applied bool, err error) {
	cur, err := s.GetTask(taskID)
	if err != nil {
		return nil, false, err
	}
	next, kind, reason, ok := NextStatus(cur.Status, cur.WaitingKind, cur.ConfirmMode, ev)
	if !ok {
		return cur, false, nil
	}
	return s.CommitTaskTransition(cur, next, kind, reason, actor, runID)
}

// commitTaskTransition 一次状态转移落库：任务行条件更新＋状态记录同事务。条件带读到的状态
// （乐观锁基线）——并发事件先改了状态则本次不覆盖，返回当前最新任务。
func (s *Store) CommitTaskTransition(cur *Task, next, kind, reason, actor, runID string) (t *Task, applied bool, err error) {
	ts := now()
	doneAt, cancelledAt := any(cur.DoneAt), any(cur.CancelledAt)
	if next == TaskDone {
		doneAt, cancelledAt = ts, ""
	} else if next == TaskCancelled {
		doneAt, cancelledAt = "", ts
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return nil, false, err
	}
	res, err := tx.Exec(`UPDATE task SET status=?, waiting_kind=?, done_at=?, cancelled_at=?, updated_at=? WHERE id=? AND status=?`,
		next, kind, doneAt, cancelledAt, ts, cur.ID, cur.Status)
	if err != nil {
		tx.Rollback()
		return nil, false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		tx.Rollback()
		latest, gerr := s.GetTask(cur.ID)
		return latest, false, gerr
	}
	if _, err := tx.Exec(`INSERT INTO task_status_log (id, task_id, from_status, to_status, waiting_kind, reason, run_id, actor, created_at)
 VALUES (?,?,?,?,?,?,?,?,?)`, NewID(), cur.ID, cur.Status, next, kind, reason, runID, actor, ts); err != nil {
		tx.Rollback()
		return nil, false, err
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	updated, err := s.GetTask(cur.ID)
	return updated, true, err
}

// ReconcileInterruptedTaskRuns 启动对账（REQ-637-6740/M445-6740）：进程重启会掐断进行中的运行，收不到
// 终态事件——状态为进行中的任务回「待开始」，状态记录原因 service_restart（行为者 system）。
// 须在服务开始接受运行**之前**调用（启动时没有活跃运行是本对账成立的前提；进行中的后台委派同样已被
// MarkOrphanDelegates 标 stopped，等委派的任务一并回退）。返回回退的任务数。
func (s *Store) ReconcileInterruptedTaskRuns() (int, error) {
	tasks, err := s.ListTasks(TaskFilter{Status: TaskInProgress, TopLevel: false})
	if err != nil {
		return 0, err
	}
	n := 0
	for _, t := range tasks {
		if _, applied, err := s.CommitTaskTransition(t, TaskTodo, "", "service_restart", ActorSystem, ""); err != nil {
			return n, err
		} else if applied {
			n++
		}
	}
	return n, nil
}
