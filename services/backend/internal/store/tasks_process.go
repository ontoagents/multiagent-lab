package store

// REQ-657-2230/M465-2230 父任务级过程视图与回放导出（场景方案 §5.4）：对任何有子任务的父任务，把全家的
// 事件合并成一条过程线并给出聚合指标。数据全部派生自既有表（run_event／task_status_log／task／计划
// JSON），零迁移、零新增事件类型；指标派生与单 run 过程账本同一个纯函数（DeriveRunMetrics）。机制不含
// 场景词汇。接口见 api/handlers_tasks_process.go。

import (
	"database/sql"
	"encoding/json"
	"strings"
	"time"
)

// ProcessKeyTypes 合并事件默认只取的关键事件类型：运行生命周期、消息成段、工具调用、审批、裁决、成员与
// 委派、产物。流式增量（message.delta／reasoning.delta）与调试细节（model.step／debug.cli）不在这里——
// 要看全量须显式勾选。
var ProcessKeyTypes = []string{
	"run.started", "run.finished", "run.error", "run.interrupted", "run.resumed", "run.paused",
	"run.preempted", "run.warning",
	"message.segment",
	"tool.call", "tool.result",
	"approval.request", "approval.granted", "approval.denied", "hook.denied",
	"verify.completed", "verify.failed",
	"conflict.detected", "conflict.resolved",
	"steer.pushed", "steer.applied",
	"subagent.enter", "subagent.exit", "subagent.delegate",
	"artifact.saved",
}

// 合并事件体量护栏（场景方案 §5.4：默认只取关键类型、分页有上限）。导出无上限——REQ-671 迭代
// （2026-12-23）：原 20000 条 413 拒绝反转取消，复杂任务必须可整任务导出（单机自部署，文件多大由用户自决）。
const (
	ProcessEventDefaultLimit = 200  // 合并事件分页默认条数
	ProcessEventMaxLimit     = 1000 // 单页上限
)

// ProcessOrchestratorNode 编排器（父任务自身的会话）在合并事件里的节点标识——父任务的运行不对应计划节点。
const ProcessOrchestratorNode = "__parent"

// ProcessOrchestratorTitle 编排器在合并事件与节点表里的显示名。
const ProcessOrchestratorTitle = "编排（父任务）"

// metricTypes 指标派生用到的事件类型（DeriveRunMetrics 的输入面）。
var metricTypes = []string{
	"run.finished", "tool.call", "subagent.enter", "subagent.exit", "subagent.delegate",
	"approval.request", "approval.granted", "approval.denied", "run.interrupted",
	"steer.pushed", "hook.denied", "run.preempted", "workflow.node",
}

// ProcessStage 过程视图的阶段行。
type ProcessStage struct {
	StageNo int    `json:"stage_no"`
	Name    string `json:"name"`
	Gate    string `json:"gate"`
}

// ProcessNode 过程视图节点表的一行：计划节点、任务行状态、负责人、起止时间（取自任务状态记录）与运行情况。
type ProcessNode struct {
	ID            string   `json:"id"`
	StageNo       int      `json:"stage_no"`
	Index         int      `json:"index"`
	Title         string   `json:"title"`
	State         string   `json:"state"`
	DependsOn     []string `json:"depends_on,omitempty"`
	BlockedReason string   `json:"blocked_reason,omitempty"`
	WaitingReason string   `json:"waiting_reason,omitempty"`
	AssigneeType  string   `json:"assignee_type,omitempty"`
	AssigneeID    string   `json:"assignee_id,omitempty"`
	AssigneeName  string   `json:"assignee_name,omitempty"` // 负责人现名（REQ-671 迭代——导出文件人可读；实体已删为空，前端回落 id）
	TaskID        string   `json:"task_id,omitempty"`
	StartedAt     string   `json:"started_at,omitempty"` // 首次进入进行中（没有则取最早的状态记录）
	EndedAt       string   `json:"ended_at,omitempty"`   // 进入终态（完成／取消）的时间；未了结为空
	ActiveMS      int64    `json:"active_ms"`            // 进行中累计时长（仍在进行中的区间计到查询时刻）
	RunCount      int      `json:"run_count,omitempty"`
	TotalTokens   int      `json:"total_tokens,omitempty"`
	EventCount    int      `json:"event_count,omitempty"`
}

// ProcessMetrics 全家聚合指标：参与度与介入在合并事件上派生（与单 run 指标同一个函数——参与度按成员
// 累加、介入计数累加），另出运行数、首末事件的墙钟跨度与逐节点耗时。
type ProcessMetrics struct {
	RunMetrics
	RunCount  int         `json:"run_count"`
	SpanMS    int64       `json:"span_ms"`
	StartedAt string      `json:"started_at,omitempty"`
	EndedAt   string      `json:"ended_at,omitempty"`
	NodeSpans []PhaseSpan `json:"node_spans,omitempty"` // 名称＝节点标题，时长＝进行中累计
}

// TaskProcess 父任务级过程视图。
type TaskProcess struct {
	TaskID        string          `json:"task_id"`
	Title         string          `json:"title"`
	Status        string          `json:"status"`
	WaitingKind   string          `json:"waiting_kind"`
	Stages        []ProcessStage  `json:"stages"`
	Nodes         []ProcessNode   `json:"nodes"`
	Orchestrator  *ProcessNode    `json:"orchestrator,omitempty"` // 父任务自身的会话（编排器的运行）
	Metrics       *ProcessMetrics `json:"metrics,omitempty"`      // 全家没有落库事件时缺省
	EventCount    int             `json:"event_count"`            // 全家落库事件总数
	KeyEventCount int             `json:"key_event_count"`        // 其中关键类型的条数
	Exportable    bool            `json:"exportable"`
	ExportBlocked string          `json:"export_blocked_reason,omitempty"`
}

// ProcessEvent 合并事件的一行：既有事件字段原样（可直接喂给离线回放），外加所属任务与节点。
type ProcessEvent struct {
	RunEvent
	TaskID    string `json:"task_id,omitempty"`
	NodeID    string `json:"node_id,omitempty"`
	NodeTitle string `json:"node_title,omitempty"`
}

// ProcessEventQuery 合并事件查询：按节点、类型前缀过滤与分页。
type ProcessEventQuery struct {
	NodeID string   // 节点 id；ProcessOrchestratorNode＝编排器
	Types  []string // 类型前缀（给定即取代默认的关键类型集）
	All    bool     // true＝全量事件类型
	Offset int
	Limit  int
}

// ProcessEventPage 合并事件一页。
type ProcessEventPage struct {
	Items  []*ProcessEvent `json:"items"`
	Total  int             `json:"total"`
	Offset int             `json:"offset"`
	Limit  int             `json:"limit"`
}

// processFamily 父任务全家：父任务、计划、节点视图与绑定会话。
type processFamily struct {
	parent   *Task
	plan     *StagePlan
	views    []PlanNodeView
	convTask map[string]*Task // 会话 id → 绑定它的任务行
	convs    []string         // 会话 id 清单（父任务在前，其次任务行顺序——稳定）
}

// loadProcessFamily 取父任务全家的基础数据。
func (s *Store) loadProcessFamily(parentID string) (*processFamily, error) {
	parent, err := s.GetTask(parentID)
	if err != nil {
		return nil, err
	}
	children, err := s.ListTasks(TaskFilter{ParentID: parentID, TopLevel: false})
	if err != nil {
		return nil, err
	}
	plan, err := ParseStagePlan(parent.Plan)
	if err != nil {
		return nil, err
	}
	if plan != nil {
		NormalizePlan(plan)
	}
	fam := &processFamily{
		parent: parent, plan: plan, views: BuildPlanNodeViews(plan, children),
		convTask: map[string]*Task{},
	}
	// 有任务行却没有节点视图（不是拆分形态的历史父任务）——按任务行各补一个节点，过程视图不丢行
	if len(fam.views) == 0 {
		for _, c := range children {
			fam.views = append(fam.views, PlanNodeView{ID: "row:" + c.ID, StageNo: c.StageNo, Title: c.Title, State: c.Status, TaskID: c.ID, Task: c})
		}
	}
	if parent.ConversationID != "" {
		fam.convTask[parent.ConversationID] = parent
		fam.convs = append(fam.convs, parent.ConversationID)
	}
	for _, c := range children {
		if c.ConversationID == "" {
			continue
		}
		if _, seen := fam.convTask[c.ConversationID]; !seen {
			fam.convs = append(fam.convs, c.ConversationID)
		}
		fam.convTask[c.ConversationID] = c
	}
	return fam, nil
}

// nodeOfTask 任务行对应的节点视图。
func (f *processFamily) nodeOfTask(taskID string) *PlanNodeView {
	if taskID == "" {
		return nil
	}
	for i := range f.views {
		if f.views[i].TaskID == taskID {
			return &f.views[i]
		}
	}
	return nil
}

// assigneeName 负责人现名（REQ-671 迭代：过程视图/导出文件人可读）——实体已删返回空，前端回落 id。
func (s *Store) assigneeName(typ, id string) string {
	if id == "" {
		return ""
	}
	if typ == "" {
		typ = AssigneeAgent
	}
	switch typ {
	case AssigneeProject:
		if p, err := s.GetProject(id); err == nil {
			return p.Name
		}
	default:
		if a, err := s.GetAgent(id); err == nil {
			return a.Name
		}
	}
	return ""
}

// assigneeOf 节点负责人：已落实取任务行；未落实按计划节点的指派（没写＝继承父任务的负责人）。
func (f *processFamily) assigneeOf(v *PlanNodeView) (string, string) {
	if v.Task != nil {
		return v.Task.AssigneeType, v.Task.AssigneeID
	}
	if f.plan != nil {
		for i := range f.plan.Stages {
			for j := range f.plan.Stages[i].Subtasks {
				sub := &f.plan.Stages[i].Subtasks[j]
				if PlanNodeID(i, j, *sub) != v.ID {
					continue
				}
				switch {
				case sub.AssigneeType == AssigneeProject && sub.AssigneeID != "":
					return AssigneeProject, sub.AssigneeID
				case strings.TrimSpace(sub.AssigneeID) != "":
					return AssigneeAgent, sub.AssigneeID
				}
				return f.parent.AssigneeType, f.parent.AssigneeID
			}
		}
	}
	return f.parent.AssigneeType, f.parent.AssigneeID
}

// placeholders SQL IN 清单的占位符（空清单＝NULL，恒不命中）。
func placeholders(n int) string {
	if n <= 0 {
		return "NULL"
	}
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// scanRunEventRows 事件行扫描（run_event 的七列读面）。
func scanRunEventRows(rows *sql.Rows) ([]*RunEvent, error) {
	defer rows.Close()
	var out []*RunEvent
	for rows.Next() {
		var e RunEvent
		var data sql.NullString
		if err := rows.Scan(&e.ID, &e.ConversationID, &e.RunID, &e.Type, &data, &e.CreatedAt, &e.SchemaVersion); err != nil {
			return nil, err
		}
		e.Data = data.String
		out = append(out, &e)
	}
	return out, rows.Err()
}

// processConvStats 一个绑定会话的落库情况。
type processConvStats struct {
	Events    int
	Runs      int
	KeyEvents int
	FirstAt   string
	LastAt    string
	Tokens    int
}

// processConvStatsQ 全家各会话的事件量、运行数、关键事件数与首末时间。
func (s *Store) processConvStatsQ(convs []string) (map[string]*processConvStats, error) {
	out := map[string]*processConvStats{}
	if len(convs) == 0 {
		return out, nil
	}
	// 占位符按 SQL 文本里的出现次序绑定：先是 type IN，再是 conversation_id IN
	args := make([]any, 0, len(convs)+len(ProcessKeyTypes))
	for _, t := range ProcessKeyTypes {
		args = append(args, t)
	}
	for _, c := range convs {
		args = append(args, c)
	}
	rows, err := s.DB.Query(`SELECT conversation_id, COUNT(*), COUNT(DISTINCT NULLIF(run_id,'')),
 SUM(CASE WHEN type IN (`+placeholders(len(ProcessKeyTypes))+`) THEN 1 ELSE 0 END), MIN(created_at), MAX(created_at)
 FROM run_event WHERE conversation_id IN (`+placeholders(len(convs))+`) GROUP BY conversation_id`, args...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var convID string
		var st processConvStats
		if err := rows.Scan(&convID, &st.Events, &st.Runs, &st.KeyEvents, &st.FirstAt, &st.LastAt); err != nil {
			rows.Close()
			return nil, err
		}
		out[convID] = &st
	}
	err = rows.Err()
	rows.Close()
	return out, err
}

// processMetricEvents 指标派生的输入：全家会话里派生用得到的事件类型（时间正序）。
func (s *Store) processMetricEvents(convs []string) ([]*RunEvent, error) {
	if len(convs) == 0 {
		return nil, nil
	}
	args := make([]any, 0, len(convs)+len(metricTypes))
	for _, c := range convs {
		args = append(args, c)
	}
	for _, t := range metricTypes {
		args = append(args, t)
	}
	rows, err := s.DB.Query(`SELECT id,conversation_id,run_id,type,data,created_at,COALESCE(schema_version,1)
 FROM run_event WHERE conversation_id IN (`+placeholders(len(convs))+`) AND type IN (`+placeholders(len(metricTypes))+`)
 ORDER BY created_at, id`, args...)
	if err != nil {
		return nil, err
	}
	return scanRunEventRows(rows)
}

// runFinishedUsage run.finished 载荷里的用量——两种形状都认：进程内顶层；沙箱透传的 agentd 平台信封
// {…,data:{…}}。总量取 usage.total_tokens，没有则按 usage_by_agent 相加。
func runFinishedUsage(data string) int {
	var top struct {
		Usage struct {
			TotalTokens int `json:"total_tokens"`
		} `json:"usage"`
		Members []struct {
			TotalTokens int `json:"total_tokens"`
		} `json:"usage_by_agent"`
	}
	var env struct {
		Data struct {
			Usage struct {
				TotalTokens int `json:"total_tokens"`
			} `json:"usage"`
			Members []struct {
				TotalTokens int `json:"total_tokens"`
			} `json:"usage_by_agent"`
		} `json:"data"`
	}
	_ = json.Unmarshal([]byte(data), &top)
	_ = json.Unmarshal([]byte(data), &env)
	if top.Usage.TotalTokens > 0 {
		return top.Usage.TotalTokens
	}
	if env.Data.Usage.TotalTokens > 0 {
		return env.Data.Usage.TotalTokens
	}
	sum := 0
	for _, m := range top.Members {
		sum += m.TotalTokens
	}
	if sum > 0 {
		return sum
	}
	for _, m := range env.Data.Members {
		sum += m.TotalTokens
	}
	return sum
}

// processStatusLogs 全家任务的状态记录（按任务分组）。
func (s *Store) processStatusLogs(parentID string) (map[string][]*TaskStatusLog, error) {
	rows, err := s.DB.Query(`SELECT l.id, l.task_id, l.from_status, l.to_status, l.waiting_kind, l.reason, l.run_id, l.actor, l.created_at
 FROM task_status_log l JOIN task t ON t.id = l.task_id
 WHERE t.id = ? OR t.parent_id = ? ORDER BY l.created_at, l.id`, parentID, parentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]*TaskStatusLog{}
	for rows.Next() {
		var l TaskStatusLog
		if err := rows.Scan(&l.ID, &l.TaskID, &l.FromStatus, &l.ToStatus, &l.WaitingKind, &l.Reason, &l.RunID, &l.Actor, &l.CreatedAt); err != nil {
			return nil, err
		}
		out[l.TaskID] = append(out[l.TaskID], &l)
	}
	return out, rows.Err()
}

// timingFromLogs 由任务状态记录推出起止时间与进行中累计时长（纯函数）。started＝首次进入进行中的时间
// （没有进行过则取最早一条记录）；ended＝进入完成或取消的时间，未了结为空；进行中的区间遇下一条状态
// 记录即闭合，仍在进行中的区间计到 now。
func timingFromLogs(logs []*TaskStatusLog, now string) (started, ended string, activeMS int64) {
	openSince := ""
	for _, l := range logs {
		if openSince != "" {
			activeMS += msBetween(openSince, l.CreatedAt)
			openSince = ""
		}
		if l.ToStatus == TaskInProgress {
			if started == "" {
				started = l.CreatedAt
			}
			openSince = l.CreatedAt
		} else if (l.ToStatus == TaskDone || l.ToStatus == TaskCancelled) && ended == "" {
			ended = l.CreatedAt
		}
	}
	if started == "" && len(logs) > 0 {
		started = logs[0].CreatedAt
	}
	if openSince != "" {
		activeMS += msBetween(openSince, now)
	}
	return started, ended, activeMS
}

// processExportable 导出闸（场景方案 §5.4：父任务到整体确认或全部节点终态后才可导出——进行中导出会得到
// 永远不完整的文件）。父任务已完成、已取消或等你整体确认即可；否则要求全部节点都到终态（完成／取消／跳过）
// ——未落实的节点不算。返回是否可导出与不可导出的原因。
func processExportable(parent *Task, nodes []ProcessNode) (bool, string) {
	if parent.Status == TaskDone || parent.Status == TaskCancelled || (parent.Status == TaskWaiting && parent.WaitingKind == WaitDeliverable) {
		return true, ""
	}
	for _, n := range nodes {
		switch n.State {
		case NodeDone, NodeCancelled, NodeSkipped:
		default: // 未落实、受阻、待开始、进行中、等待——都不是终态
			return false, "任务尚未了结（未到整体确认，子任务也没有全部到终态）——了结后再导出，过程才完整"
		}
	}
	if len(nodes) > 0 {
		return true, ""
	}
	return false, "任务尚未了结——了结后再导出，过程才完整"
}

// TaskProcess 父任务级过程视图：节点表、聚合指标与导出闸。
func (s *Store) TaskProcess(parentID string) (*TaskProcess, error) {
	fam, err := s.loadProcessFamily(parentID)
	if err != nil {
		return nil, err
	}
	parent := fam.parent
	p := &TaskProcess{TaskID: parent.ID, Title: parent.Title, Status: parent.Status, WaitingKind: parent.WaitingKind}
	if fam.plan != nil && fam.plan.Split {
		for i, st := range fam.plan.Stages {
			p.Stages = append(p.Stages, ProcessStage{StageNo: i + 1, Name: st.Name, Gate: st.Gate})
		}
	}
	stats, err := s.processConvStatsQ(fam.convs)
	if err != nil {
		return nil, err
	}
	mevs, err := s.processMetricEvents(fam.convs)
	if err != nil {
		return nil, err
	}
	// 各会话的用量来自 run.finished 载荷
	for _, e := range mevs {
		if e.Type == "run.finished" {
			if st := stats[e.ConversationID]; st != nil {
				st.Tokens += runFinishedUsage(e.Data)
			}
		}
	}
	logs, err := s.processStatusLogs(parentID)
	if err != nil {
		return nil, err
	}
	nowTS := now().Format(time.RFC3339Nano)
	fillConv := func(n *ProcessNode, t *Task) {
		if t == nil || t.ConversationID == "" {
			return
		}
		if st := stats[t.ConversationID]; st != nil {
			n.RunCount, n.EventCount, n.TotalTokens = st.Runs, st.Events, st.Tokens
		}
	}
	p.Nodes = []ProcessNode{}
	for i := range fam.views {
		v := &fam.views[i]
		n := ProcessNode{ID: v.ID, StageNo: v.StageNo, Index: v.Index, Title: v.Title, State: v.State,
			DependsOn: v.DependsOn, BlockedReason: v.Blocked, WaitingReason: v.Waiting}
		n.AssigneeType, n.AssigneeID = fam.assigneeOf(v)
		n.AssigneeName = s.assigneeName(n.AssigneeType, n.AssigneeID)
		if v.Task != nil {
			n.TaskID = v.Task.ID
			n.StartedAt, n.EndedAt, n.ActiveMS = timingFromLogs(logs[v.Task.ID], nowTS)
		}
		fillConv(&n, v.Task)
		p.Nodes = append(p.Nodes, n)
	}
	if parent.ConversationID != "" {
		o := &ProcessNode{ID: ProcessOrchestratorNode, Title: ProcessOrchestratorTitle, State: parent.Status}
		o.AssigneeType, o.AssigneeID, o.TaskID = parent.AssigneeType, parent.AssigneeID, parent.ID
		o.AssigneeName = s.assigneeName(o.AssigneeType, o.AssigneeID)
		o.StartedAt, o.EndedAt, o.ActiveMS = timingFromLogs(logs[parent.ID], nowTS)
		fillConv(o, parent)
		p.Orchestrator = o
	}
	if rm := DeriveRunMetrics("", mevs); rm != nil {
		pm := &ProcessMetrics{RunMetrics: *rm}
		var first, last time.Time
		for _, st := range stats {
			pm.RunCount += st.Runs
			if t, err := parseTimePtr(st.FirstAt); err == nil && (first.IsZero() || t.Before(first)) {
				first, pm.StartedAt = t, st.FirstAt
			}
			if t, err := parseTimePtr(st.LastAt); err == nil && t.After(last) {
				last, pm.EndedAt = t, st.LastAt
			}
		}
		pm.SpanMS = msBetween(pm.StartedAt, pm.EndedAt)
		for _, n := range p.Nodes {
			if n.StartedAt != "" {
				pm.NodeSpans = append(pm.NodeSpans, PhaseSpan{Name: n.Title, DurationMS: n.ActiveMS, Open: n.EndedAt == ""})
			}
		}
		p.Metrics = pm
	}
	for _, st := range stats {
		p.EventCount += st.Events
		p.KeyEventCount += st.KeyEvents
	}
	p.Exportable, p.ExportBlocked = processExportable(parent, p.Nodes)
	return p, nil
}

// ListProcessEvents 合并事件：父任务与子任务绑定会话的事件，按时间排序，可按节点、类型前缀过滤和分页。
// 默认只取关键类型；All 取全量；Types 给定则按前缀匹配（取代默认的关键类型集）。单页条数有上限。
func (s *Store) ListProcessEvents(parentID string, q ProcessEventQuery) (*ProcessEventPage, error) {
	fam, err := s.loadProcessFamily(parentID)
	if err != nil {
		return nil, err
	}
	limit := q.Limit
	if limit <= 0 {
		limit = ProcessEventDefaultLimit
	}
	if limit > ProcessEventMaxLimit {
		limit = ProcessEventMaxLimit
	}
	if q.Offset < 0 {
		q.Offset = 0
	}
	page := &ProcessEventPage{Items: []*ProcessEvent{}, Offset: q.Offset, Limit: limit}
	convs := fam.convs
	if q.NodeID != "" {
		convs = nil
		if q.NodeID == ProcessOrchestratorNode {
			convs = oneConv(fam.parent.ConversationID)
		} else {
			for i := range fam.views {
				if fam.views[i].ID == q.NodeID && fam.views[i].Task != nil {
					convs = oneConv(fam.views[i].Task.ConversationID)
					break
				}
			}
		}
	}
	where := "conversation_id IN (" + placeholders(len(convs)) + ")"
	args := []any{}
	for _, c := range convs {
		args = append(args, c)
	}
	switch {
	case len(convs) == 0:
		page.Total = 0
		return page, nil
	case q.All:
	case len(q.Types) > 0:
		var conds []string
		for _, t := range q.Types {
			if t = strings.TrimSpace(t); t == "" {
				continue
			}
			conds = append(conds, "substr(type,1,length(?))=?")
			args = append(args, t, t)
		}
		if len(conds) > 0 {
			where += " AND (" + strings.Join(conds, " OR ") + ")"
		}
	default:
		where += " AND type IN (" + placeholders(len(ProcessKeyTypes)) + ")"
		for _, t := range ProcessKeyTypes {
			args = append(args, t)
		}
	}
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM run_event WHERE `+where, args...).Scan(&page.Total); err != nil {
		return nil, err
	}
	if q.Offset >= page.Total {
		return page, nil
	}
	pageArgs := append(append([]any{}, args...), limit, q.Offset)
	rows, err := s.DB.Query(`SELECT id,conversation_id,run_id,type,data,created_at,COALESCE(schema_version,1)
 FROM run_event WHERE `+where+` ORDER BY created_at, id LIMIT ? OFFSET ?`, pageArgs...)
	if err != nil {
		return nil, err
	}
	evs, err := scanRunEventRows(rows)
	if err != nil {
		return nil, err
	}
	page.Items = annotateProcessEvents(fam, evs)
	return page, nil
}

// ListProcessEventsAll 导出用：全家全部落库事件（不限类型、不限条数——REQ-671 迭代取消 20000 上限，
// 整任务一起导；时间正序）。
func (s *Store) ListProcessEventsAll(parentID string) ([]*ProcessEvent, error) {
	fam, err := s.loadProcessFamily(parentID)
	if err != nil {
		return nil, err
	}
	if len(fam.convs) == 0 {
		return []*ProcessEvent{}, nil
	}
	args := make([]any, 0, len(fam.convs))
	for _, c := range fam.convs {
		args = append(args, c)
	}
	rows, err := s.DB.Query(`SELECT id,conversation_id,run_id,type,data,created_at,COALESCE(schema_version,1)
 FROM run_event WHERE conversation_id IN (`+placeholders(len(fam.convs))+`) ORDER BY created_at, id`, args...)
	if err != nil {
		return nil, err
	}
	evs, err := scanRunEventRows(rows)
	if err != nil {
		return nil, err
	}
	return annotateProcessEvents(fam, evs), nil
}

// annotateProcessEvents 给事件标上所属任务与节点（编排器的运行标 ProcessOrchestratorNode）。
func annotateProcessEvents(fam *processFamily, evs []*RunEvent) []*ProcessEvent {
	out := make([]*ProcessEvent, 0, len(evs))
	for _, e := range evs {
		pe := &ProcessEvent{RunEvent: *e}
		if t := fam.convTask[e.ConversationID]; t != nil {
			pe.TaskID = t.ID
			if t.ID == fam.parent.ID {
				pe.NodeID, pe.NodeTitle = ProcessOrchestratorNode, ProcessOrchestratorTitle
			} else if v := fam.nodeOfTask(t.ID); v != nil {
				pe.NodeID, pe.NodeTitle = v.ID, v.Title
			} else {
				pe.NodeTitle = t.Title
			}
		}
		out = append(out, pe)
	}
	return out
}

// oneConv 单会话清单（空会话 id＝空清单）。
func oneConv(id string) []string {
	if id == "" {
		return nil
	}
	return []string{id}
}
