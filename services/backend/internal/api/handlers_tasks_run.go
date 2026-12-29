package api

// REQ-637-6740/M445-6740 任务运行与状态联动端点（124 号 §4.2/§4.3/§5）：启动（SSE）、评论（可选触发
// 运行：有活跃运行＝steer 插话，否则新运行）、确认完成、打回、停止、取消、时间线。
//
// 任务状态只经状态机改（store.ApplyTaskEvent）：发起类动作（启动/评论触发/打回）由本文件写入事件，
// 运行中的联动（run.started/终态→状态）由 chat.TaskRunObserver 挂核心运行路径回执——绑定会话从
// 别处（智能体页、定时续跑）被直接使用时状态照常联动。运行管线与 runConversation 同构（sseRun＋
// runFinalizeHooks）。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/ontoagents/ontoagents/backend/internal/chat"
	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// 任务发起时发给模型的缺省指令（任务简报在系统提示词里，指令只需点明动作）。
const (
	taskStartInstruction  = "请开始执行当前任务。"
	taskResumeInstruction = "请继续执行当前任务。"
)

// taskRunReq 运行发起端点的可选载荷（请求体可为空）。
type taskRunReq struct {
	Input        string `json:"input"` // 发给模型的指令（仅 start；空=缺省指令）
	DebugLevel   int    `json:"debug_level"`
	DebugPersist bool   `json:"debug_persist"`
}

// taskLaunch 一次任务运行发起的参数（启动／评论触发／打回共用入口）。
type taskLaunch struct {
	event        store.TaskEventKind // 写入状态机的发起事件（start / comment_trigger / reject）
	comment      string              // 随运行落评论行的内容（打回意见／触发性评论；启动为空）
	input        string              // 发给模型的指令（空=按发起种类取缺省指令）
	debug        int
	debugPersist bool
}

// decodeJSONAllowEmpty 请求体可为空的 JSON 解码（任务端点允许无载荷直接调用）。
func decodeJSONAllowEmpty(r *http.Request, v any) error {
	if r.Body == nil {
		return nil
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		return &store.HTTPError{Status: http.StatusBadRequest, Msg: "read request body: " + err.Error()}
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	if err := json.Unmarshal(data, v); err != nil {
		return &store.HTTPError{Status: http.StatusBadRequest, Msg: "invalid JSON body: " + err.Error()}
	}
	return nil
}

// startTask POST /api/tasks/{id}/start——发起一次运行（SSE，同 runConversation 契约；meta 带 task_id）。
// 暂停中的绑定会话即续跑（ResumePaused）。已完成/已取消的任务不能启动。
func (s *Server) startTask(w http.ResponseWriter, r *http.Request) {
	task, err := s.Store.GetTask(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	var req taskRunReq
	if err := decodeJSONAllowEmpty(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	s.launchTask(w, task, taskLaunch{event: store.EvStart, input: req.Input, debug: req.DebugLevel, debugPersist: req.DebugPersist})
}

// ensureTaskConversation 取任务的绑定会话（124 号 §4.3 D2：任务与执行会话一对一）——首次启动创建并
// 绑定；绑定会话已被删除则重建（历史随会话删除——用户操作）。同任务的并发启动以先绑上者为准。
// 智能体任务：scope=agent，agent_id=负责人，engineering_id=任务所属工程，标题=任务标题；创建时继承
// 工程默认（CreateConversation 写时复制）。团队任务（REQ-640-e9c6/M448-e9c6）：scope=project，
// project_id=负责人项目，标题=任务标题；**不强带任务所属工程默认**（D8——会话归属互斥，项目保留
// 会话形式；项目归属工程则照旧转发默认值，CreateConversation 既有逻辑）。
func (s *Server) ensureTaskConversation(task *store.Task) (*store.Conversation, error) {
	if task.ConversationID != "" {
		conv, err := s.Store.GetConversation(task.ConversationID)
		if err == nil {
			return conv, nil
		}
		if !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
	}
	s.taskMu.Lock()
	defer s.taskMu.Unlock()
	// 双检：拿到锁时并发启动可能已建好会话
	if latest, err := s.Store.GetTask(task.ID); err == nil && latest.ConversationID != "" {
		if conv, err := s.Store.GetConversation(latest.ConversationID); err == nil {
			task.ConversationID = latest.ConversationID
			return conv, nil
		}
	}
	var conv *store.Conversation
	var err error
	if task.AssigneeType == store.AssigneeProject {
		conv, err = s.Store.CreateConversation(&store.Conversation{
			Scope: "project", ProjectID: &task.AssigneeID, Title: task.Title,
		})
	} else {
		conv, err = s.Store.CreateConversation(&store.Conversation{
			Scope: "agent", AgentID: &task.AssigneeID, EngineeringID: &task.EngineeringID, Title: task.Title,
		})
	}
	if err != nil {
		return nil, err
	}
	bound, ok, err := s.Store.BindTaskConversation(task.ID, conv.ID)
	if err != nil {
		return nil, err
	}
	if !ok {
		_ = s.Store.DeleteConversation(conv.ID) // 并发启动先绑上者为准
		task.ConversationID = bound.ConversationID
		return s.Store.GetConversation(bound.ConversationID)
	}
	task.ConversationID = conv.ID
	// 绑定前的会话对象不带 task_id（反向指针刚写入）——重读，运行管线据 conv.TaskID 注入简报与状态联动
	fresh, err := s.Store.GetConversation(conv.ID)
	if err != nil {
		return nil, err
	}
	return fresh, nil
}

// launchTask 任务运行发起入口：状态校验 → 绑定会话 → 活跃运行闸 → 状态机事件 → SSE 运行。
// SSE 开始前的失败以 HTTP 错误返回；开始后的失败以 run.error 事件输出（同 runConversation 契约）。
func (s *Server) launchTask(w http.ResponseWriter, task *store.Task, p taskLaunch) {
	switch task.Status {
	case store.TaskDone:
		writeJSON(w, http.StatusConflict, map[string]string{"error": "任务已完成——不能再发起运行"})
		return
	case store.TaskCancelled:
		writeJSON(w, http.StatusConflict, map[string]string{"error": "任务已取消——不能再发起运行"})
		return
	}
	conv, err := s.ensureTaskConversation(task)
	if err != nil {
		writeErr(w, err)
		return
	}
	// 运行目标先解析（智能体任务=负责人；团队任务=项目协调者，REQ-640-e9c6/M448-e9c6）——
	// 失败在写状态机之前 400（任务停在 todo，不留「进行中却起不来」的悬置态）
	agent, _, err := s.runTargetAgent(conv)
	if err != nil {
		writeErr(w, err)
		return
	}
	if s.Chat.IsRunning(conv.ID) {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "任务运行中——要补充要求请用评论插话（trigger 且运行中＝steer），或先停止再发送", "status": task.Status,
		})
		return
	}
	runID := store.NewID()
	if _, _, err := s.Store.ApplyTaskEvent(task.ID, store.TaskEvent{Kind: p.event}, store.ActorUser, runID); err != nil {
		writeErr(w, err)
		return
	}
	if strings.TrimSpace(p.comment) != "" {
		if _, err := s.Store.CreateTaskComment(task.ID, p.comment, runID); err != nil {
			writeErr(w, err)
			return
		}
	}
	input := p.input
	if strings.TrimSpace(input) == "" {
		input = taskStartInstruction
		if n, _ := s.Store.ListMessages(conv.ID); len(n) > 0 {
			input = taskResumeInstruction // 会话已有历史（停止后重启）：续跑口吻
		}
	}
	s.streamTaskRun(w, task, conv, agent, runID, input, p.debug, p.debugPersist)
}

// streamTaskRun 任务运行的 SSE 段（与 runConversation 同管线）：meta → 发起运行（暂停会话走续跑）→
// 运行前失败补记 run.error → 收尾四钩子。agent 由 launchTask 预解析（团队任务=项目协调者）。
func (s *Server) streamTaskRun(w http.ResponseWriter, task *store.Task, conv *store.Conversation, agent *store.Agent, runID, input string, debug int, debugPersist bool) {
	agent = chat.ApplyConversationModelOverride(conv, agent) // REQ-291：会话级模型覆盖
	sr, err := newSSERun(w)
	if err != nil {
		writeErr(w, err)
		return
	}
	sr.runID = runID
	sr.writeEvent("meta", map[string]any{
		"run_id": runID, "conversation_id": conv.ID, "agent_name": agent.Name, "task_id": task.ID,
		"resumed": conv.PauseState != "",
	})
	// 运行 ctx 与请求 ctx 解耦（REQ-527/M334 同口径：断连不取消运行，事件照常落库）
	runCtx, runCancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer runCancel()
	var res *chat.RunResult
	var runErr error
	if conv.PauseState != "" {
		// 暂停会话：沿 checkpoint 续跑（指令先落消息流，全量历史重建可见）
		_, res, runErr = s.Chat.ResumePausedRun(runCtx, conv, agent, runID, input, debug, debugPersist, sr.emit)
	} else {
		res, runErr = s.Chat.Run(runCtx, conv, agent, runID, input, debug, debugPersist, sr.emit)
	}
	if runErr != nil {
		ev := chat.NewErrorEvent(runID, "run_failed", runErr.Error())
		// 运行前失败（装配失败／模型未配置等）没有终态事件：落库 run.error——时间线可见，任务状态经钩子
		// 回执「等你·失败」。并发闸失败不补记：活跃运行自己会回执状态，补记会把任务误标失败。
		if !sr.sawTerminal && !errors.Is(runErr, chat.ErrConversationBusy) {
			s.Chat.RecordRunError(conv, ev)
		}
		sr.writeEvent(ev.Type, ev)
	}
	s.runFinalizeHooks(conv, agent, runID, res, sr.writeEvent)
}

// taskCommentReq 评论载荷。
type taskCommentReq struct {
	Content      string `json:"content"`
	Trigger      bool   `json:"trigger"` // true=触发运行：有活跃运行＝steer 插话（轮界接续），否则新运行
	DebugLevel   int    `json:"debug_level"`
	DebugPersist bool   `json:"debug_persist"`
}

// commentTask POST /api/tasks/{id}/comments——评论；trigger=true 且有活跃运行＝steer（202），否则发起
// 新运行（SSE）；trigger=false 只落评论（201）。已完成/已取消的任务仍可评论但不触发。
func (s *Server) commentTask(w http.ResponseWriter, r *http.Request) {
	task, err := s.Store.GetTask(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	var req taskCommentReq
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if strings.TrimSpace(req.Content) == "" {
		writeErr(w, &store.HTTPError{Status: http.StatusBadRequest, Msg: "content 不能为空"})
		return
	}
	if !req.Trigger {
		c, err := s.Store.CreateTaskComment(task.ID, req.Content, "")
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, c)
		return
	}
	if task.Status == store.TaskDone || task.Status == store.TaskCancelled {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "任务已结束——评论不再触发运行（去掉 trigger 可只留评论）"})
		return
	}
	conv, err := s.ensureTaskConversation(task)
	if err != nil {
		writeErr(w, err)
		return
	}
	if s.Chat.IsRunning(conv.ID) {
		ok, err := s.Chat.Steer(conv.ID, req.Content)
		if err != nil {
			writeErr(w, err)
			return
		}
		if !ok {
			writeJSON(w, http.StatusConflict, map[string]any{"error": "任务运行中但当前运行不接受插话——请等运行结束，或先停止再发送"})
			return
		}
		c, err := s.Store.CreateTaskComment(task.ID, req.Content, s.Chat.ActiveRunID(conv.ID))
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"steered": true, "comment": c})
		return
	}
	s.launchTask(w, task, taskLaunch{event: store.EvCommentTrigger, comment: req.Content, input: req.Content, debug: req.DebugLevel, debugPersist: req.DebugPersist})
}

// confirmTask POST /api/tasks/{id}/confirm——确认完成（仅「等你·待确认交付」；重复确认幂等返回已完成）。
func (s *Server) confirmTask(w http.ResponseWriter, r *http.Request) {
	task, err := s.Store.GetTask(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	if task.Status == store.TaskDone {
		writeJSON(w, http.StatusOK, map[string]any{"task": task, "confirmed": true})
		return
	}
	if task.Status != store.TaskWaiting || task.WaitingKind != store.WaitDeliverable {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "任务当前没有待确认的交付（状态：" + task.Status + " " + task.WaitingKind + "）", "status": task.Status,
		})
		return
	}
	t, _, err := s.Store.ApplyTaskEvent(task.ID, store.TaskEvent{Kind: store.EvUserConfirm}, store.ActorUser, "")
	if err != nil {
		writeErr(w, err)
		return
	}
	// REQ-642 T7／REQ-654-e9bf：子任务确认→调度器推进父任务（就绪的下游落实启动／整体确认／唤醒编排器）
	if t.ParentID != "" {
		s.advancePlan(t.ParentID, "child_confirmed")
	}
	writeJSON(w, http.StatusOK, map[string]any{"task": t, "confirmed": true})
}

// taskRejectReq 打回载荷。
type taskRejectReq struct {
	Content      string `json:"content"`
	DebugLevel   int    `json:"debug_level"`
	DebugPersist bool   `json:"debug_persist"`
}

// rejectTask POST /api/tasks/{id}/reject {content}——打回并写意见：意见落评论并发起新运行（SSE）。
// 仅「等你」的任务可打回（待开始用启动／评论触发，运行中用插话）。
func (s *Server) rejectTask(w http.ResponseWriter, r *http.Request) {
	task, err := s.Store.GetTask(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	var req taskRejectReq
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if strings.TrimSpace(req.Content) == "" {
		writeErr(w, &store.HTTPError{Status: http.StatusBadRequest, Msg: "打回意见不能为空"})
		return
	}
	if task.Status != store.TaskWaiting {
		msg := "只有等你的任务可以打回"
		switch task.Status {
		case store.TaskDone:
			msg = "任务已完成——不能再打回"
		case store.TaskCancelled:
			msg = "任务已取消——不能再打回"
		case store.TaskInProgress:
			msg = "任务运行中——请用评论插话，或先停止再发送"
		case store.TaskTodo:
			msg = "任务还没有可打回的结果——请启动或用评论触发"
		}
		writeJSON(w, http.StatusConflict, map[string]string{"error": msg, "status": task.Status})
		return
	}
	s.launchTask(w, task, taskLaunch{event: store.EvUserReject, comment: req.Content, input: req.Content, debug: req.DebugLevel, debugPersist: req.DebugPersist})
}

// stopTask POST /api/tasks/{id}/stop——停止当前运行与名下运行中的后台委派（REQ-640-e9c6：
// 停任务连带停委派，stopped 留档可冷恢复）。任务回「待开始」由运行终态事件经钩子落定（异步）
// ——前端按 in_progress 轮询刷新。
func (s *Server) stopTask(w http.ResponseWriter, r *http.Request) {
	task, err := s.Store.GetTask(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	stopped := false
	if task.ConversationID != "" {
		stopped = s.Chat.Stop(task.ConversationID)
		if s.Delegates != nil {
			s.Delegates.StopAllForParent(task.ConversationID)
		}
	}
	latest, err := s.Store.GetTask(task.ID)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"stopped": stopped, "task": latest})
}

// cancelTask POST /api/tasks/{id}/cancel——取消任务（任意状态；幂等）：先停活跃运行与名下后台委派
// 再转已取消。停止产生的终态事件晚到时被已取消态吸收，不回退状态。
func (s *Server) cancelTask(w http.ResponseWriter, r *http.Request) {
	task, err := s.Store.GetTask(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	if task.ConversationID != "" {
		s.Chat.Stop(task.ConversationID)
		if s.Delegates != nil {
			s.Delegates.StopAllForParent(task.ConversationID)
		}
	}
	t, _, err := s.Store.ApplyTaskEvent(task.ID, store.TaskEvent{Kind: store.EvUserCancel}, store.ActorUser, "")
	if err != nil {
		writeErr(w, err)
		return
	}
	// REQ-654-e9bf：取消子任务可能让计划整体了结，或让其显式下游受阻——推进一次调度
	if t.ParentID != "" {
		s.advancePlan(t.ParentID, "child_cancelled")
	}
	writeJSON(w, http.StatusOK, map[string]any{"task": t, "cancelled": t.Status == store.TaskCancelled})
}

// taskTimelineItem 时间线条目：状态记录（status）、评论（comment）、运行卡（run）、交付卡
// （deliverable，REQ-639-9ff3/M447-9ff3）。
type taskTimelineItem struct {
	Kind        string               `json:"kind"`
	ID          string               `json:"id"`
	CreatedAt   string               `json:"created_at"`
	RunID       string               `json:"run_id,omitempty"`
	Status      *store.TaskStatusLog `json:"status,omitempty"`
	Comment     *store.TaskComment   `json:"comment,omitempty"`
	Run         *taskRunCard         `json:"run,omitempty"`
	Deliverable json.RawMessage      `json:"deliverable,omitempty"`
}

// taskRunCard 运行卡（绑定会话 run.started→终态聚合；124 号 §4.4：摘要、耗时、用量、成员分工）。
type taskRunCard struct {
	StartedAt  string `json:"started_at"`
	FinishedAt string `json:"finished_at,omitempty"`
	Reason     string `json:"reason,omitempty"` // completed/interrupted/stopped/paused/verify_failed/max_iterations/error
	ElapsedMs  int64  `json:"elapsed_ms,omitempty"`
	TotalToken int    `json:"total_tokens,omitempty"`
	// Members 成员分工（REQ-557 usage_by_agent——团队任务协调者委派链的成员维度归因）
	Members []TaskRunMember `json:"members,omitempty"`
}

// TaskRunMember 成员分工行。
type TaskRunMember struct {
	Agent       string `json:"agent"`
	TotalTokens int    `json:"total_tokens"`
}

// taskTimeline GET /api/tasks/{id}/timeline——合并时间线，时间倒序（124 号 §4.4 四类条目：
// 运行卡〔绑定会话 run.started→终态聚合〕/评论/状态记录/交付卡〔最近一次，task.deliverable 单槽〕）。
func (s *Server) taskTimeline(w http.ResponseWriter, r *http.Request) {
	taskID := r.PathValue("id")
	task, err := s.Store.GetTask(taskID)
	if err != nil {
		writeErr(w, err)
		return
	}
	logs, err := s.Store.ListTaskStatusLogs(taskID)
	if err != nil {
		writeErr(w, err)
		return
	}
	comments, err := s.Store.ListTaskComments(taskID)
	if err != nil {
		writeErr(w, err)
		return
	}
	items := make([]taskTimelineItem, 0, len(logs)+len(comments)+8)
	for i := len(logs) - 1; i >= 0; i-- {
		l := logs[i]
		items = append(items, taskTimelineItem{Kind: "status", ID: l.ID, CreatedAt: l.CreatedAt, RunID: l.RunID, Status: l})
	}
	for i := len(comments) - 1; i >= 0; i-- {
		c := comments[i]
		items = append(items, taskTimelineItem{Kind: "comment", ID: c.ID, CreatedAt: c.CreatedAt, RunID: c.RunID, Comment: c})
	}
	// 运行卡：绑定会话 run_events 按 run_id 聚合（run.started 起，run.finished/run.error 终）
	if task.ConversationID != "" {
		for _, card := range s.runCards(task.ConversationID) {
			items = append(items, card.item)
			// 交付卡=最近一次（task.deliverable 单槽，run_id 对上才挂——旧运行的运行卡不带卡）
			if card.reason == "completed" || card.reason == "verify_failed" || card.reason == "max_iterations" {
				if len(task.Deliverable) > 0 {
					var d struct {
						RunID string `json:"run_id"`
					}
					if json.Unmarshal(task.Deliverable, &d) == nil && d.RunID == card.runID {
						items = append(items, taskTimelineItem{Kind: "deliverable", ID: "deliverable_" + card.runID,
							CreatedAt: card.finishedAt, RunID: card.runID, Deliverable: task.Deliverable})
					}
				}
			}
		}
	}
	sort.SliceStable(items, func(i, j int) bool { return taskItemTime(items[i].CreatedAt).After(taskItemTime(items[j].CreatedAt)) })
	if items == nil {
		items = []taskTimelineItem{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// timelineRunCard 运行卡聚合结果（含时间线条目）。
type timelineRunCard struct {
	runID      string
	reason     string
	finishedAt string
	item       taskTimelineItem
}

// runCards 绑定会话的运行卡聚合（run.started→终态；倒序由外层排序统一处理）。
// runEvents 全量拉取后内存分组（学习尺度——单会话事件量有限；REQ-527 回放同量级）。
func (s *Server) runCards(convID string) []timelineRunCard {
	events, err := s.Store.ListEvents(convID)
	if err != nil {
		return nil
	}
	runs := map[string]*taskRunCard{}
	order := []string{}
	reasons := map[string]string{}
	finishedAt := map[string]string{}
	for _, e := range events {
		switch e.Type {
		case "run.started":
			if _, seen := runs[e.RunID]; !seen {
				runs[e.RunID] = &taskRunCard{StartedAt: e.CreatedAt}
				order = append(order, e.RunID)
			}
		case "run.finished", "run.error":
			if _, seen := runs[e.RunID]; !seen {
				runs[e.RunID] = &taskRunCard{StartedAt: e.CreatedAt}
				order = append(order, e.RunID)
			}
			if _, done := reasons[e.RunID]; !done { // 多路终态取先到（对比窗格等罕见情形）
				reasons[e.RunID] = e.Type
				finishedAt[e.RunID] = e.CreatedAt
				c := runs[e.RunID]
				c.FinishedAt = e.CreatedAt
				// 两种载荷形状都认：进程内顶层；沙箱透传（runDocker）的 agentd 平台信封 {…,data:{…}}。
				var top struct {
					Reason    string `json:"reason"`
					ElapsedMs int64  `json:"elapsed_ms"`
					Usage     struct {
						TotalTokens int `json:"total_tokens"`
					} `json:"usage"`
					Members []TaskRunMember `json:"usage_by_agent"`
				}
				var env struct {
					Data struct {
						Reason    string `json:"reason"`
						ElapsedMs int64  `json:"elapsed_ms"`
						Usage     struct {
							TotalTokens int `json:"total_tokens"`
						} `json:"usage"`
						Members []TaskRunMember `json:"usage_by_agent"`
					} `json:"data"`
				}
				_ = json.Unmarshal([]byte(e.Data), &top)
				_ = json.Unmarshal([]byte(e.Data), &env)
				members := top.Members
				if len(members) == 0 {
					members = env.Data.Members
				}
				c.ElapsedMs = top.ElapsedMs
				if c.ElapsedMs == 0 {
					c.ElapsedMs = env.Data.ElapsedMs
				}
				c.TotalToken = top.Usage.TotalTokens
				if c.TotalToken == 0 {
					c.TotalToken = env.Data.Usage.TotalTokens
				}
				c.Members = members
				if e.Type == "run.error" {
					reasons[e.RunID] = "error"
				} else {
					r := top.Reason
					if r == "" {
						r = env.Data.Reason
					}
					if r == "" {
						r = "completed" // 外部后端历史载荷无 reason——完成语义兜底
					}
					reasons[e.RunID] = r
				}
				c.Reason = reasons[e.RunID]
			}
		}
	}
	out := make([]timelineRunCard, 0, len(order))
	for _, runID := range order {
		c := runs[runID]
		out = append(out, timelineRunCard{
			runID:      runID,
			reason:     reasons[runID],
			finishedAt: finishedAt[runID],
			item: taskTimelineItem{
				Kind: "run", ID: "run_" + runID, CreatedAt: c.StartedAt, RunID: runID,
				Run: c,
			},
		})
	}
	return out
}

// taskItemTime 时间线条目时间戳解析（任务表 created_at 为驱动的文本时间格式；解析不出取零值——
// 稳定排序保持原序）。
func taskItemTime(s string) time.Time {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999 -0700 MST", "2006-01-02 15:04:05.999999999 -0700"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}
