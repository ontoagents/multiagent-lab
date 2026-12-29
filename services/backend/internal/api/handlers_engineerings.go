package api

// REQ-548/M355 工程领域容器 REST（Q-24 分层批① M1a；106 号 §五）。
// 五端点：GET/POST /api/engineerings、GET/PUT/DELETE /api/engineerings/{id}。
// 工程承载创建时默认值（KB 库/本体方案/默认智能体）、任务（124 号）与记忆；任务运行随 REQ-637/640。
// REQ-636-0ed0/M444-0ed0（D18）：路径自 /api/workspaces 更名；过渡别名与旧输入键随 REQ-641-0c2d
// T6 本轮摘除（前端 T3 已切正名，迁移 096 后直挂对话回落，旧形态无消费方）。

import (
	"net/http"

	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// registerEngineeringRoutes 工程实体、项目归属子路由与工程记忆——正名 /api/engineerings* 与
// /api/projects/{id}/engineering*（过渡别名已随 REQ-641-0c2d T6 摘除；REQ-583 直挂追赶两端点
// 同轮退役——迁移 096 后直挂对话回落智能体页，追赶无对象）。
func (s *Server) registerEngineeringRoutes() {
	m := s.Mux
	m.HandleFunc("GET /api/engineerings", s.listEngineerings)
	m.HandleFunc("POST /api/engineerings", s.createEngineering)
	m.HandleFunc("GET /api/engineerings/{id}", s.getEngineering)
	m.HandleFunc("PUT /api/engineerings/{id}", s.updateEngineering)
	m.HandleFunc("DELETE /api/engineerings/{id}", s.deleteEngineering)
	// REQ-551/M358：工程记忆（Q-24 分层批④收官——候选确认+召回挂载；可审计口径）
	m.HandleFunc("GET /api/engineerings/{id}/memories", s.listMemories)
	m.HandleFunc("POST /api/engineerings/{id}/memories", s.createMemory)
	// REQ-550/M357：项目归属工程（PUT 归属/解除+POST 应用到现有会话幂等批量——项目层转发保留）
	m.HandleFunc("PUT /api/projects/{id}/engineering", s.setProjectEngineering)
	m.HandleFunc("POST /api/projects/{id}/engineering/apply", s.applyProjectEngineering)
}

func (s *Server) listEngineerings(w http.ResponseWriter, r *http.Request) {
	eng, err := s.Store.ListEngineerings()
	if err != nil {
		writeErr(w, err)
		return
	}
	if eng == nil {
		eng = []*store.Engineering{}
	}
	writeJSON(w, http.StatusOK, eng)
}

func (s *Server) createEngineering(w http.ResponseWriter, r *http.Request) {
	var eng store.Engineering
	if err := decodeJSON(r, &eng); err != nil {
		writeErr(w, err)
		return
	}
	created, err := s.Store.CreateEngineering(&eng)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) getEngineering(w http.ResponseWriter, r *http.Request) {
	eng, err := s.Store.GetEngineering(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, eng)
}

func (s *Server) updateEngineering(w http.ResponseWriter, r *http.Request) {
	var eng store.Engineering
	if err := decodeJSON(r, &eng); err != nil {
		writeErr(w, err)
		return
	}
	eng.ID = r.PathValue("id")
	updated, err := s.Store.UpdateEngineering(&eng)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) deleteEngineering(w http.ResponseWriter, r *http.Request) {
	if err := s.Store.DeleteEngineering(r.PathValue("id")); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "1"})
}
