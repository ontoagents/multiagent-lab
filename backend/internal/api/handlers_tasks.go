package api

// REQ-636-0ed0/M444-0ed0 任务实体 REST（124 号 §5）：列表（看板数据）/新建/详情/更新/删除。
// REQ-637-6740/M445-6740：建即跑、详情附绑定会话与上下文回执；运行联动端点见 handlers_tasks_run.go。

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/ontoagents/ontoagents/backend/internal/fsutil"
	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// registerTaskRoutes 任务实体路由。
func (s *Server) registerTaskRoutes() {
	m := s.Mux
	m.HandleFunc("GET /api/tasks", s.listTasks)
	m.HandleFunc("POST /api/tasks", s.createTask)
	// REQ-671-220a：从回放文件实例化本地任务（存为本地任务·待启动；字面段优先于 {id} 通配）
	m.HandleFunc("POST /api/tasks/from-replay", s.createTaskFromReplay)
	m.HandleFunc("GET /api/tasks/{id}", s.getTask)
	m.HandleFunc("PUT /api/tasks/{id}", s.updateTask)
	m.HandleFunc("DELETE /api/tasks/{id}", s.deleteTask)
	// REQ-637-6740：运行联动
	m.HandleFunc("POST /api/tasks/{id}/start", s.startTask)
	m.HandleFunc("POST /api/tasks/{id}/comments", s.commentTask)
	m.HandleFunc("POST /api/tasks/{id}/confirm", s.confirmTask)
	m.HandleFunc("POST /api/tasks/{id}/reject", s.rejectTask)
	m.HandleFunc("POST /api/tasks/{id}/stop", s.stopTask)
	m.HandleFunc("POST /api/tasks/{id}/cancel", s.cancelTask)
	m.HandleFunc("GET /api/tasks/{id}/timeline", s.taskTimeline)
	// REQ-673：任务产物文件文本预览（安全根=生效工作目录，与运行期文件工具同一解析）
	m.HandleFunc("GET /api/tasks/{id}/file", s.getTaskFile)
	// REQ-657-2230：父任务级过程视图与回放导出（聚合视图／合并事件／导出）
	m.HandleFunc("GET /api/tasks/{id}/process", s.taskProcess)
	m.HandleFunc("GET /api/tasks/{id}/process/events", s.taskProcessEvents)
	m.HandleFunc("GET /api/tasks/{id}/process/export", s.taskProcessExport)
	// REQ-642-c3b2 T7：分层任务（子任务按阶段分组/路线图确认与打回）
	m.HandleFunc("GET /api/tasks/{id}/children", s.taskChildren)
	m.HandleFunc("POST /api/tasks/{id}/plan/confirm", s.taskPlanConfirm)
	m.HandleFunc("POST /api/tasks/{id}/plan/reject", s.taskPlanReject)
	// REQ-654-e9bf：受阻节点的人工处置（跳过／仍然启动）
	m.HandleFunc("POST /api/tasks/{id}/plan/nodes/{node}/resolve", s.taskPlanNodeResolve)
	// REQ-643-034b T8：沉淀为工作流技能
	m.HandleFunc("POST /api/tasks/{id}/distill", s.taskDistill)
}

// listTasks GET /api/tasks?engineering_id=&status=&q=&assignee_id=——默认只返回顶层任务（看板只放
// 顶层任务）；parent_id=<id> 取该父任务的子任务，top=false 取全部层级。
func (s *Server) listTasks(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	tasks, err := s.Store.ListTasks(store.TaskFilter{
		EngineeringID: q.Get("engineering_id"),
		Status:        q.Get("status"),
		Query:         q.Get("q"),
		AssigneeID:    q.Get("assignee_id"),
		TopLevel:      q.Get("top") != "false",
		ParentID:      q.Get("parent_id"),
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	if tasks == nil {
		tasks = []*store.Task{}
	}
	writeJSON(w, http.StatusOK, tasks)
}

// taskReq 建任务载荷。start=true 即建即跑（返回 SSE，同 start 端点契约）；负责人缺省=工程默认智能体。
// skill_id（REQ-643 T8）=任务级手动指定的工作流技能（空=编排器按技能描述自行匹配）。
type taskReq struct {
	EngineeringID string   `json:"engineering_id"`
	Title         string   `json:"title"`
	Description   string   `json:"description"`
	Acceptance    []string `json:"acceptance"`
	AssigneeType  string   `json:"assignee_type"`
	AssigneeID    string   `json:"assignee_id"`
	ConfirmMode   string   `json:"confirm_mode"`
	WorkDir       string   `json:"work_dir"`
	SkillID       string   `json:"skill_id"`
	Start         bool     `json:"start"`
}

// normalizeTaskWorkDir 任务工作目录入库前归一化（~ 展开 / Windows 盘符归一，沿 normalizeProjectLocalDir
// 同口径）：空=未填（用智能体默认目录）；归一化后仍非绝对路径 → 400。
func normalizeTaskWorkDir(dir string) (string, error) {
	d := fsutil.NormalizeDir(dir)
	if d == "." {
		d = ""
	}
	if d != "" && !fsutil.IsAbsDir(d) {
		return "", &store.HTTPError{Status: http.StatusBadRequest, Msg: "work_dir 必须是绝对路径（以 / 开头，Windows 用 C:\\ 开头，或以 ~ 开头，保存时自动展开 ~）；收到: " + d}
	}
	return d, nil
}

func (s *Server) createTask(w http.ResponseWriter, r *http.Request) {
	var req taskReq
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	workDir, err := normalizeTaskWorkDir(req.WorkDir)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := s.checkTaskSkill(req.SkillID); err != nil {
		writeErr(w, err)
		return
	}
	created, err := s.Store.CreateTask(&store.Task{
		EngineeringID: req.EngineeringID, Title: req.Title, Description: req.Description,
		Acceptance: req.Acceptance, AssigneeType: req.AssigneeType, AssigneeID: req.AssigneeID,
		ConfirmMode: req.ConfirmMode, WorkDir: workDir, SkillID: req.SkillID,
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	if !req.Start {
		writeJSON(w, http.StatusCreated, created)
		return
	}
	s.launchTask(w, created, taskLaunch{event: store.EvStart})
}

// taskFromReplayReq REQ-671-220a「存为本地任务（待运行）」载荷：任务面由导入侧映射 UI 提供（负责人
// 已映射为本地实体 id、技能同名重映射后传本地 id）；plan 为回放文件 plan_propose 事件的 arguments
// 原文（字段名与 StagePlan 对齐）。薄端点＝打包建父任务（CreateTask，todo 态待启动）＋落计划——
// 不启动运行、不灌历史事件（原执行过程仍以文件为事实源，离线查看）。
type taskFromReplayReq struct {
	EngineeringID string          `json:"engineering_id"`
	Title         string          `json:"title"`
	Description   string          `json:"description"`
	Acceptance    []string        `json:"acceptance"`
	AssigneeType  string          `json:"assignee_type"`
	AssigneeID    string          `json:"assignee_id"`
	WorkDir       string          `json:"work_dir"`
	SkillID       string          `json:"skill_id"`
	Plan          json.RawMessage `json:"plan,omitempty"`
}

// createTaskFromReplay POST /api/tasks/from-replay——从回放文件实例化本地任务（REQ-671-220a）。
// 计划经 ValidatePlan 机制校验＋NormalizePlan 补缺省标识，并清掉来源环境的落实回写（task_id/
// launched/skipped 是原环境的生命线状态，不随剧本迁移——新建的是 todo 副本，done 为状态机吸收态）；
// 计划节点负责人逐个复核为本地实体（人话退回），计划为空＝不拆分单层任务照常可建。
func (s *Server) createTaskFromReplay(w http.ResponseWriter, r *http.Request) {
	var req taskFromReplayReq
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	workDir, err := normalizeTaskWorkDir(req.WorkDir)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := s.checkTaskSkill(req.SkillID); err != nil {
		writeErr(w, err)
		return
	}
	t := &store.Task{
		EngineeringID: req.EngineeringID, Title: req.Title, Description: req.Description,
		Acceptance: req.Acceptance, AssigneeType: req.AssigneeType, AssigneeID: req.AssigneeID,
		WorkDir: workDir, SkillID: req.SkillID,
	}
	if raw := strings.TrimSpace(string(req.Plan)); raw != "" && raw != "null" {
		var p store.StagePlan
		if err := json.Unmarshal(req.Plan, &p); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "plan 不是合法的计划 JSON（须为 plan_propose 的 arguments 结构）: " + err.Error()})
			return
		}
		for i := range p.Stages {
			for j := range p.Stages[i].Subtasks {
				p.Stages[i].Subtasks[j].TaskID = ""
				p.Stages[i].Subtasks[j].Launched = false
				p.Stages[i].Subtasks[j].Skipped = false
			}
		}
		if err := store.ValidatePlan(&p); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		for i, stg := range p.Stages {
			for j, sub := range stg.Subtasks {
				if strings.TrimSpace(sub.AssigneeID) == "" {
					continue
				}
				typ := sub.AssigneeType
				if typ == "" {
					typ = store.AssigneeAgent
				}
				if err := s.Store.CheckTaskAssignee(typ, sub.AssigneeID); err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]string{
						"error": fmt.Sprintf("阶段 %d 子任务 %d 的负责人在本地不存在（%s：%s）——请先在映射里为它选择本地负责人", i+1, j+1, typ, sub.AssigneeID)})
					return
				}
			}
		}
		store.NormalizePlan(&p)
		b, err := json.Marshal(p)
		if err != nil {
			writeErr(w, err)
			return
		}
		t.Plan = b
	}
	created, err := s.Store.CreateTask(t)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

// taskDetail 任务详情＝任务字段（平铺）＋绑定会话＋上下文回执数据（124 号 §4.3）。
type taskDetail struct {
	*store.Task
	Conversation *store.Conversation `json:"conversation"` // 绑定的执行会话（未启动= null；会话生效值即其自身字段）
	Context      taskContext         `json:"context"`
	// Node REQ-654-e9bf：子任务在其父计划里的节点视图（依赖与完成情况；顶层任务省略）
	Node *store.PlanNodeView `json:"node,omitempty"`
}

// taskContext 上下文回执数据（只做呈现，不新增机制）：工程默认值、记忆作用域、任务工作目录及其生效值、
// 本任务的生效上游。
type taskContext struct {
	Engineering      *store.Engineering `json:"engineering"`        // 任务所属工程（默认知识库/本体方案/默认智能体）
	MemoryScope      string             `json:"memory_scope"`       // engineering=参与工程记忆读写；空=不参与
	WorkDir          string             `json:"work_dir"`           // 任务填写的目录（空=未填）
	WorkDirEffective string             `json:"work_dir_effective"` // 生效目录：任务目录 > 智能体目录 > 平台默认
	// Upstream REQ-655-8c1b：本任务生效上游的落实情况（子任务运行时已完成的上游交付摘要会注入其简报）
	Upstream []taskUpstreamRef `json:"upstream,omitempty"`
}

// taskUpstreamRef 上游节点行。
type taskUpstreamRef struct {
	NodeID string `json:"node_id"`
	Title  string `json:"title"`
	State  string `json:"state"`
	TaskID string `json:"task_id,omitempty"`
}

func (s *Server) getTask(w http.ResponseWriter, r *http.Request) {
	t, err := s.Store.GetTask(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	d := taskDetail{Task: t, Context: taskContext{WorkDir: t.WorkDir}}
	if eng, err := s.Store.GetEngineering(t.EngineeringID); err == nil {
		d.Context.Engineering = eng
	}
	if t.ConversationID != "" {
		if conv, err := s.Store.GetConversation(t.ConversationID); err == nil {
			d.Conversation = conv
			d.Context.MemoryScope = s.taskMemoryScope(conv)
		}
	}
	d.Context.WorkDirEffective = s.Chat.TaskWorkRootOf(t, d.Conversation)
	// 子任务：节点视图（依赖完成情况）与生效上游
	if node, all, err := s.Store.TaskPlanNode(t); err == nil && node != nil {
		d.Node = node
		byID := map[string]*store.PlanNodeView{}
		for i := range all {
			byID[all[i].ID] = &all[i]
		}
		for _, uid := range node.Upstream {
			if u := byID[uid]; u != nil {
				d.Context.Upstream = append(d.Context.Upstream, taskUpstreamRef{NodeID: u.ID, Title: u.Title, State: u.State, TaskID: u.TaskID})
			}
		}
	}
	writeJSON(w, http.StatusOK, d)
}

// getTaskFile GET /api/tasks/{id}/file?path=：读取任务产物文件文本预览（REQ-673；1MB 上限沿文件视图口径）。
// 安全根=任务生效工作目录（TaskWorkRootOf，与运行期文件工具同一解析）。path 接受相对路径；
// 也接受目录内绝对路径——交付卡产物记录的是绝对路径，先归一为相对再 SafeJoin 防越界。
func (s *Server) getTaskFile(w http.ResponseWriter, r *http.Request) {
	t, err := s.Store.GetTask(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	var conv *store.Conversation
	if t.ConversationID != "" {
		conv, _ = s.Store.GetConversation(t.ConversationID)
	}
	root := s.Chat.TaskWorkRootOf(t, conv)
	if root == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "任务未解析出生效工作目录（未启动且无任务/负责人目录）"})
		return
	}
	p := strings.TrimSpace(r.URL.Query().Get("path"))
	if p == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "path 必填"})
		return
	}
	if filepath.IsAbs(p) {
		rel, relErr := filepath.Rel(root, p)
		if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "路径不在任务生效工作目录内"})
			return
		}
		p = rel
	}
	full, err := fsutil.SafeJoin(root, p)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "路径越界"})
		return
	}
	fi, err := os.Stat(full)
	if err != nil || fi.IsDir() {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "文件不存在"})
		return
	}
	if fi.Size() > 1<<20 { // 1MB 预览上限（沿智能体/项目文件视图口径）
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "文件过大，请用本地编辑器打开"})
		return
	}
	b, err := os.ReadFile(full)
	if err != nil {
		writeErr(w, err)
		return
	}
	w.Header().Set("Content-Type", contentTypeOf(full))
	_, _ = w.Write(b)
}

// taskMemoryScope 任务会话的记忆作用域（与工程记忆旁路管线的 resolveEngineeringID 同一解析）：// 智能体任务会话挂任务所属工程；团队任务会话经负责人项目转发其归属工程（D8：不强带任务所属工程）。
// 有作用域=engineering，否则空。
func (s *Server) taskMemoryScope(conv *store.Conversation) string {
	if conv.EngineeringID != nil && *conv.EngineeringID != "" {
		return "engineering"
	}
	if conv.ProjectID != nil && *conv.ProjectID != "" {
		if p, err := s.Store.GetProject(*conv.ProjectID); err == nil && p.EngineeringID != "" {
			return "engineering"
		}
	}
	return ""
}

// taskUpdateReq 改任务载荷：标题/描述/验收标准/目录全量覆盖；负责人两字段皆空=不改，
// 带值则仅 todo 可改（124 号 §5）；skill_id 空串=不改，带值仅 todo 可改（REQ-643 T8）。
type taskUpdateReq struct {
	Title        string   `json:"title"`
	Description  string   `json:"description"`
	Acceptance   []string `json:"acceptance"`
	WorkDir      string   `json:"work_dir"`
	AssigneeType string   `json:"assignee_type"`
	AssigneeID   string   `json:"assignee_id"`
	SkillID      string   `json:"skill_id"`
}

func (s *Server) updateTask(w http.ResponseWriter, r *http.Request) {
	var req taskUpdateReq
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	workDir, err := normalizeTaskWorkDir(req.WorkDir)
	if err != nil {
		writeErr(w, err)
		return
	}
	prev, err := s.Store.GetTask(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	if req.SkillID != "" {
		if err := s.checkTaskSkill(req.SkillID); err != nil {
			writeErr(w, err)
			return
		}
	}
	// 已启动过的任务（已有绑定会话）不改负责人类型：智能体会话无法改作团队会话
	if prev.ConversationID != "" && req.AssigneeType != "" && req.AssigneeType != prev.AssigneeType {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "任务已启动过，负责人类型不能再改（执行会话已绑定）"})
		return
	}
	updated, err := s.Store.UpdateTask(&store.Task{
		ID: prev.ID, Title: req.Title, Description: req.Description, Acceptance: req.Acceptance,
		WorkDir: workDir, AssigneeType: req.AssigneeType, AssigneeID: req.AssigneeID, SkillID: req.SkillID,
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	// 待开始任务改负责人：已绑定的执行会话随之改绑——后续运行由新负责人接续同一上下文
	if prev.ConversationID != "" && updated.AssigneeID != prev.AssigneeID && updated.AssigneeType == store.AssigneeAgent {
		if err := s.Store.SetConversationAgent(prev.ConversationID, updated.AssigneeID); err != nil {
			writeErr(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) deleteTask(w http.ResponseWriter, r *http.Request) {
	prev, err := s.Store.GetTask(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := s.Store.DeleteTask(prev.ID); err != nil {
		writeErr(w, err)
		return
	}
	// REQ-654-e9bf：删除子任务行可能让计划整体了结，或让其显式下游受阻——推进一次调度
	if prev.ParentID != "" {
		s.advancePlan(prev.ParentID, "child_deleted")
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "1"})
}

// checkTaskSkill 任务级手动指定的工作流技能存在性校验（REQ-643 T8）：空=未指定放行；
// 指定了不存在的技能 400（装配期提示词如实降级不够诚实——入口先挡）。
func (s *Server) checkTaskSkill(skillID string) error {
	if skillID == "" {
		return nil
	}
	if _, err := s.Store.GetSkill(skillID); err != nil {
		return &store.HTTPError{Status: http.StatusBadRequest, Msg: "skill_id 不存在（工作流技能须为技能库中的技能）: " + skillID}
	}
	return nil
}
