package api

// REQ-636-0ed0/M444-0ed0 任务实体 REST（124 号 §5）：列表（看板数据）/新建/详情/更新/删除五端点。
// 启动、评论触发、确认/打回、停止/取消与时间线依赖任务运行联动，随 REQ-637~639 接线后开放——
// 此处不留半成品端点。

import (
	"net/http"

	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// registerTaskRoutes 任务实体路由。
func (s *Server) registerTaskRoutes() {
	m := s.Mux
	m.HandleFunc("GET /api/tasks", s.listTasks)
	m.HandleFunc("POST /api/tasks", s.createTask)
	m.HandleFunc("GET /api/tasks/{id}", s.getTask)
	m.HandleFunc("PUT /api/tasks/{id}", s.updateTask)
	m.HandleFunc("DELETE /api/tasks/{id}", s.deleteTask)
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

// taskReq 建任务载荷：状态恒 todo（start=即建即跑，随 REQ-637 开放）。负责人缺省=工程默认智能体。
type taskReq struct {
	EngineeringID string   `json:"engineering_id"`
	Title         string   `json:"title"`
	Description   string   `json:"description"`
	Acceptance    []string `json:"acceptance"`
	AssigneeType  string   `json:"assignee_type"`
	AssigneeID    string   `json:"assignee_id"`
	ConfirmMode   string   `json:"confirm_mode"`
	WorkDir       string   `json:"work_dir"`
}

func (s *Server) createTask(w http.ResponseWriter, r *http.Request) {
	var req taskReq
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	created, err := s.Store.CreateTask(&store.Task{
		EngineeringID: req.EngineeringID, Title: req.Title, Description: req.Description,
		Acceptance: req.Acceptance, AssigneeType: req.AssigneeType, AssigneeID: req.AssigneeID,
		ConfirmMode: req.ConfirmMode, WorkDir: req.WorkDir,
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) getTask(w http.ResponseWriter, r *http.Request) {
	t, err := s.Store.GetTask(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

// taskUpdateReq 改任务载荷：标题/描述/验收标准/目录全量覆盖；负责人两字段皆空=不改，
// 带值则仅 todo 可改（124 号 §5）。
type taskUpdateReq struct {
	Title        string   `json:"title"`
	Description  string   `json:"description"`
	Acceptance   []string `json:"acceptance"`
	WorkDir      string   `json:"work_dir"`
	AssigneeType string   `json:"assignee_type"`
	AssigneeID   string   `json:"assignee_id"`
}

func (s *Server) updateTask(w http.ResponseWriter, r *http.Request) {
	var req taskUpdateReq
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	updated, err := s.Store.UpdateTask(&store.Task{
		ID: r.PathValue("id"), Title: req.Title, Description: req.Description, Acceptance: req.Acceptance,
		WorkDir: req.WorkDir, AssigneeType: req.AssigneeType, AssigneeID: req.AssigneeID,
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) deleteTask(w http.ResponseWriter, r *http.Request) {
	if err := s.Store.DeleteTask(r.PathValue("id")); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "1"})
}
