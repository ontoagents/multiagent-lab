package api

// REQ-548/M355 工程领域容器 REST（Q-24 分层批① M1a；106 号 §五）。
// 五端点：GET/POST /api/engineerings、GET/PUT/DELETE /api/engineerings/{id}。
// 工程仅承载创建时默认值（KB 库/本体方案/默认智能体）与对话归属，M1 无运行期语义。
// REQ-636-0ed0/M444-0ed0（124 号 §4.7 D18）：路径自 /api/workspaces 更名，正名与过渡别名在
// registerEngineeringRoutes 同函数挂载。wire 键已随 REQ-638-cf06 T3 切至 engineering_id（旧键仅输入别名，REQ-641 摘除）。

import (
	"net/http"

	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// registerEngineeringRoutes 工程实体、项目归属子路由、工程记忆与 REQ-583 直挂追赶端点——正名
// /api/engineerings* 与 /api/projects/{id}/engineering*。单列成函数便于「别名双路径」单测经真实
// ServeMux 模式匹配覆盖（{id} 通配与精确模式的优先级由 mux 决定，直调 handler 测不到）。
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
	// REQ-550/M357：项目归属工程（PUT 归属/解除+POST 应用到现有会话幂等批量）
	m.HandleFunc("PUT /api/projects/{id}/engineering", s.setProjectEngineering)
	m.HandleFunc("POST /api/projects/{id}/engineering/apply", s.applyProjectEngineering)
	// REQ-583/M398：直挂会话默认值追赶（count 只读+显式追赶）——随直挂对话退役（REQ-641）
	m.HandleFunc("GET /api/engineerings/{id}/direct-defaults-count", s.engineeringDirectDefaultsCount)
	m.HandleFunc("POST /api/engineerings/{id}/apply", s.applyEngineeringDefaultsDirect)

	// 过渡别名（REQ-636-0ed0 T1 落地，REQ-641-0c2d T6 摘除）：前端模块 T3 切换前仍调旧路径
	// /api/workspaces* 与 /api/projects/{id}/workspace*——同一 handler 双挂，防批内前后端断裂。
	m.HandleFunc("GET /api/workspaces", s.listEngineerings)
	m.HandleFunc("POST /api/workspaces", s.createEngineering)
	m.HandleFunc("GET /api/workspaces/{id}", s.getEngineering)
	m.HandleFunc("PUT /api/workspaces/{id}", s.updateEngineering)
	m.HandleFunc("DELETE /api/workspaces/{id}", s.deleteEngineering)
	m.HandleFunc("GET /api/workspaces/{id}/memories", s.listMemories)
	m.HandleFunc("POST /api/workspaces/{id}/memories", s.createMemory)
	m.HandleFunc("PUT /api/projects/{id}/workspace", s.setProjectEngineering)
	m.HandleFunc("POST /api/projects/{id}/workspace/apply", s.applyProjectEngineering)
	m.HandleFunc("GET /api/workspaces/{id}/direct-defaults-count", s.engineeringDirectDefaultsCount)
	m.HandleFunc("POST /api/workspaces/{id}/apply", s.applyEngineeringDefaultsDirect)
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
