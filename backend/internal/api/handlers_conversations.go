package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// ---- Conversations ----

// listConversations GET /api/conversations?scope=&agent_id=&project_id=&engineering_id=——会话列表。
// 查询参 engineering_id 为正名（REQ-638-cf06 T3 wire 键切换）；workspace_id 作输入别名保留至 REQ-641。
// REQ-637-6740/D11：智能体任务会话默认不出现在列表（任务会话在智能体页隐藏，由任务详情「展开过程」
// 承载）；include_task_bound=true 显式包含（定时续跑列表等需要全量会话的调用方）。团队任务会话
// 是项目会话，照常显示。
func (s *Server) listConversations(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	convs, err := s.Store.ListConversations(store.ConversationFilter{
		Scope:            q.Get("scope"),
		AgentID:          q.Get("agent_id"),
		ProjectID:        q.Get("project_id"),
		EngineeringID:    queryAlias(q, "engineering_id", "workspace_id"),
		ExcludeTaskBound: q.Get("include_task_bound") != "true",
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	if convs == nil {
		convs = []*store.Conversation{}
	}
	writeJSON(w, http.StatusOK, convs)
}

func (s *Server) createConversation(w http.ResponseWriter, r *http.Request) {
	var c store.Conversation
	if err := decodeJSON(r, &c); err != nil {
		writeErr(w, err)
		return
	}
	if c.Scope != "agent" && c.Scope != "project" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "scope must be agent|project"})
		return
	}
	created, err := s.Store.CreateConversation(&c)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) getConversation(w http.ResponseWriter, r *http.Request) {
	c, err := s.Store.GetConversation(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (s *Server) updateConversation(w http.ResponseWriter, r *http.Request) {
	var c store.Conversation
	if err := decodeJSONAlias(r, &c, wsKeyAlias); err != nil { // REQ-638-cf06 T3：旧键输入别名
		writeErr(w, err)
		return
	}
	c.ID = r.PathValue("id")
	// REQ-400/M196：If-Match 乐观锁（同 updateAgent 口径）
	if prev, perr := s.Store.GetConversation(c.ID); perr == nil && prev != nil {
		if !checkIfMatch(w, r, prev.UpdatedAt) {
			return
		}
	}
	updated, err := s.Store.UpdateConversation(&c)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) deleteConversation(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.Store.DeleteConversation(id); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"deleted": id})
}

func (s *Server) listMessages(w http.ResponseWriter, r *http.Request) {
	msgs, err := s.Store.ListMessages(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	if msgs == nil {
		msgs = []*store.Message{}
	}
	writeJSON(w, http.StatusOK, msgs)
}

// listEvents GET /api/conversations/{id}/events?run_id=&type=&type_prefix=&limit=&offset=&order=
// REQ-217③：query 过滤扩展（不带参数=全量裸数组，向后兼容）；X-Total-Count 头恒回命中总数供分页。
func (s *Server) listEvents(w http.ResponseWriter, r *http.Request) {
	q := store.EventQuery{
		RunID:      strings.TrimSpace(r.URL.Query().Get("run_id")),
		Type:       strings.TrimSpace(r.URL.Query().Get("type")),
		TypePrefix: strings.TrimSpace(r.URL.Query().Get("type_prefix")), // REQ-281：伴生事件族前缀过滤
		Limit:      atoiDefault(r.URL.Query().Get("limit"), 0),
		Offset:     atoiDefault(r.URL.Query().Get("offset"), 0),
		Order:      strings.TrimSpace(r.URL.Query().Get("order")), // REQ-330①：desc=最新优先（收尾轮询增量取数）
	}
	events, total, err := s.Store.ListEventsQ(r.PathValue("id"), q)
	if err != nil {
		writeErr(w, err)
		return
	}
	if events == nil {
		events = []*store.RunEvent{}
	}
	w.Header().Set("X-Total-Count", strconv.Itoa(total))
	writeJSON(w, http.StatusOK, events)
}

// listMessagesPaged GET /api/conversations/{id}/messages/paged?page=&page_size=：
// REQ-413/M209 长会话护栏——分页读取（倒序定位正序还原；X-Total-Count 回总数供前端页脚）。
// 不带参数（page/page_size 缺省）返回最近一页；全量语义沿 GET /messages 不动。
func (s *Server) listMessagesPaged(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.Store.GetConversation(id); err != nil {
		writeErr(w, err)
		return
	}
	page := atoiDefault(r.URL.Query().Get("page"), 1)
	size := atoiDefault(r.URL.Query().Get("page_size"), 200)
	msgs, total, err := s.Store.ListMessagesPaged(id, page, size)
	if err != nil {
		writeErr(w, err)
		return
	}
	if msgs == nil {
		msgs = []*store.Message{}
	}
	w.Header().Set("X-Total-Count", strconv.Itoa(total))
	writeJSON(w, http.StatusOK, msgs)
}

// conversationState GET /api/conversations/{id}/state：REQ-224① 状态机抽象读模型——
// 状态族（interrupt_state/context_state/todo_json/schedule）收敛为单一快照+派生 phase。
// phase 优先级=waiting_approval / waiting_human（挂起中断，最需人注意）> running >
// scheduled > idle；家族各成员全量透出不隐藏（治理面可核对派生依据）。
func (s *Server) conversationState(w http.ResponseWriter, r *http.Request) {
	conv, err := s.Store.GetConversation(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	running := s.Chat != nil && s.Chat.IsRunning(conv.ID)
	var interrupt json.RawMessage
	if conv.InterruptState != "" {
		interrupt = json.RawMessage(conv.InterruptState)
	}
	var schedule *store.ConversationSchedule
	if sc, err := s.Store.GetSchedule(conv.ID); err == nil {
		schedule = sc
	}
	phase := "idle"
	if running {
		phase = "running"
	}
	if schedule != nil && phase == "idle" {
		phase = "scheduled"
	}
	if interrupt != nil {
		var st struct {
			Kind string `json:"kind"`
		}
		if json.Unmarshal([]byte(conv.InterruptState), &st) == nil && st.Kind == "approval" {
			phase = "waiting_approval"
		} else {
			phase = "waiting_human"
		}
	} else if conv.PauseState != "" { // REQ-558/M365：pause 挂起（区别于决策点挂起——用户主动安全点暂停）
		phase = "paused"
	}
	todoHead := conv.TodoJSON
	if n := len(todoHead); n > 300 {
		todoHead = todoHead[:300] + "…"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"conversation_id": conv.ID,
		"phase":           phase,
		"running":         running,
		"interrupt_state": interrupt,
		"scheduled":       schedule != nil,
		"schedule":        schedule,
		"todo_present":    conv.TodoJSON != "",
		"todo_head":       todoHead,
		"context_state":   conv.ContextState != "",
		"updated_at":      conv.UpdatedAt,
	})
}

// conversationStateLog GET /api/conversations/{id}/state-log?limit=：REQ-224① 状态变更留痕
// （interrupt_state/context_state/todo_json/schedule 四族 prev→next 快照，倒序）。
func (s *Server) conversationStateLog(w http.ResponseWriter, r *http.Request) {
	logs, err := s.Store.ListConversationStateLog(r.PathValue("id"), atoiDefault(r.URL.Query().Get("limit"), 200))
	if err != nil {
		writeErr(w, err)
		return
	}
	if logs == nil {
		logs = []*store.ConversationStateLog{}
	}
	writeJSON(w, http.StatusOK, logs)
}

// forkConversation POST /api/conversations/{id}/fork — REQ-478③ 派生会话：
// 以源会话当前配置+全量已落库消息派生新会话（标题「（派生）」后缀，可 body.title 覆盖）；
// 过程事件/挂起状态/todo 留原会话不拷贝（派生=继续对话，非完整快照——诚实边界）。
func (s *Server) forkConversation(w http.ResponseWriter, r *http.Request) {
	src, err := s.Store.GetConversation(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	var body struct {
		Title string `json:"title"`
	}
	if r.Body != nil {
		_ = decodeJSON(r, &body) // body 可选；坏载荷按无 title 处理
	}
	nc := *src
	nc.ID = ""
	nc.CreatedAt = ""
	nc.UpdatedAt = ""
	nc.InterruptState = ""
	nc.PauseState = "" // REQ-558/M365：fork 清空面扩展至 pause_state（沿 interrupt_state 现状）
	nc.ContextState = ""
	nc.TodoJSON = ""
	nc.Title = strings.TrimSpace(body.Title)
	if nc.Title == "" {
		nc.Title = strings.TrimSpace(src.Title)
		if nc.Title == "" {
			nc.Title = "对话"
		}
		nc.Title += "（派生）"
	}
	created, err := s.Store.CreateConversation(&nc)
	if err != nil {
		writeErr(w, err)
		return
	}
	msgs, err := s.Store.ListMessages(src.ID)
	if err != nil {
		writeErr(w, err)
		return
	}
	for _, m := range msgs {
		if _, err := s.Store.InsertMessage(&store.Message{ConversationID: created.ID, Role: m.Role, Content: m.Content, Meta: m.Meta}); err != nil {
			writeErr(w, err)
			return
		}
	}
	writeJSON(w, http.StatusCreated, created)
}

// searchMessages REQ-528/M335（P18）：会话内容检索——FTS5 trigram 跨会话按消息正文定位
// （「找回上次结论」复用动线；role=assistant 过滤可选）。FTS 不可用/查询 <3 rune 返回空集
// （前端回落标题子串过滤——两档并存）。
func (s *Server) searchMessages(w http.ResponseWriter, r *http.Request) {
	kw := strings.TrimSpace(r.URL.Query().Get("kw"))
	if len([]rune(kw)) < 3 {
		writeJSON(w, http.StatusOK, map[string]any{"hits": []any{}})
		return
	}
	hits, err := s.Store.SearchMessagesFTS(kw, r.URL.Query().Get("role"), 20)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"hits": hits})
}

// engineeringDirectDefaultsCount REQ-583/M398 第一小步：GET /api/engineerings/{id}/direct-defaults-count
// → {total, stale}（零写操作——「区内 N 个直挂会话中 M 个仍为创建时默认值」作用范围提示数据源）。
func (s *Server) engineeringDirectDefaultsCount(w http.ResponseWriter, r *http.Request) {
	total, stale, err := s.Store.CountStaleDirectDefaults(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"total": total, "stale": stale})
}

// applyEngineeringDefaultsDirect REQ-583/M398 第二小步：POST /api/engineerings/{id}/apply
// 沿 REQ-550 applyProjectEngineering 同构（幂等；只覆写仍处创建时继承值的行；用户显式动作）。
func (s *Server) applyEngineeringDefaultsDirect(w http.ResponseWriter, r *http.Request) {
	n, err := s.Store.ApplyEngineeringDefaultsToDirectConversations(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"updated": n})
}
