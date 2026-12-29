package store

import (
	"database/sql"
	"encoding/json"
	"errors"
)

func scanConversation(row interface{ Scan(...any) error }) (*Conversation, error) {
	var c Conversation
	var agentID, projectID, engineeringID, kbID, profileID, taskID sql.NullString
	var enableKB, ontoEnabled, enableSkills int
	var toolApproval, modelConnID sql.NullString
	var compOntologyID, contextMode string
	var profileIDs sql.NullString
	err := row.Scan(&c.ID, &c.Scope, &agentID, &projectID, &engineeringID, &c.Title, &kbID, &enableKB, &profileID, &ontoEnabled, &c.TopK, &c.MinScore, &c.CreatedAt, &c.UpdatedAt, &enableSkills, &c.InterruptState, &c.PauseState, &toolApproval, &c.ContextState, &c.TodoJSON, &modelConnID, &compOntologyID, &contextMode, &profileIDs, &c.TodoRunID, &taskID)
	if err != nil {
		return nil, err
	}
	if toolApproval.Valid {
		ta := toolApproval.String
		c.ToolApproval = &ta
	}
	// REQ-291：会话级模型覆盖（NOT NULL DEFAULT ''，恒非空；''=跟随智能体默认）
	if modelConnID.Valid {
		mc := modelConnID.String
		c.ModelConnID = &mc
	}
	// REQ-302/M106：会话伴生覆盖（恒非空；''=跟随智能体默认）
	c.CompanionOntologyID = &compOntologyID
	// REQ-393/M189：会话级上下文预算档（恒非空；''=跟随 Agent 级）
	c.ContextModeOverride = &contextMode
	if agentID.Valid {
		c.AgentID = &agentID.String
	}
	if projectID.Valid {
		c.ProjectID = &projectID.String
	}
	if engineeringID.Valid {
		c.EngineeringID = &engineeringID.String
	}
	if taskID.Valid {
		c.TaskID = &taskID.String // REQ-636：任务绑定会话反向指针（非空=任务执行会话）
	}
	if kbID.Valid {
		c.KBID = &kbID.String
	}
	if profileID.Valid {
		c.RuntimeProfileID = &profileID.String
	}
	// REQ-619/M427：本体运行方案多选（JSON 数组；NULL=未显式设置回落单值列）
	if profileIDs.Valid && profileIDs.String != "" {
		_ = json.Unmarshal([]byte(profileIDs.String), &c.RuntimeProfileIDs)
	}
	c.EnableKB = enableKB == 1
	c.OntologyEnabled = ontoEnabled == 1
	es := enableSkills == 1
	c.EnableSkills = &es
	return &c, nil
}

const convCols = `id,scope,agent_id,project_id,engineering_id,title,kb_id,enable_kb,runtime_profile_id,ontology_enabled,top_k,min_score,created_at,updated_at,enable_skills,interrupt_state,pause_state,tool_approval,context_state,todo_json,model_conn_id,companion_ontology_id,context_mode,runtime_profile_ids`

// convSelectCols 读取列序=convCols+todo_run_id+task_id（REQ-636-0ed0/M444-0ed0：INSERT 链不碰 task_id——
// 会话绑定任务只经 BindTaskConversation 写入，建会话载荷无法伪造绑定；REQ-668-79d0：todo_run_id 同理
// 只经 SaveConversationTodoRun 写入，建会话/派生载荷恒为空串=归属未知）。
const convSelectCols = convCols + `,todo_run_id,task_id`

// idsJSON 多选序列化（nil=nil 不覆盖/清空语义交由调用方；非 nil 编码 JSON 字符串——含空数组 '[]'=显式清空）。
func idsJSON(ids []string) any {
	if ids == nil {
		return nil
	}
	b, _ := json.Marshal(ids)
	return string(b)
}

// ConversationFilter 会话列表过滤。
type ConversationFilter struct {
	Scope         string
	AgentID       string
	ProjectID     string
	EngineeringID string // REQ-548/M355：工程归属过滤（工程树按归属列会话）
	// ExcludeTaskBound REQ-637-6740/D11（REQ-663-e3c5/M473-e3c5 反转智能体侧）：剔除智能体任务会话
	// （scope=agent 且 task_id 非空）。REQ-663 起智能体页不再剔除——任务会话回到执行主体（智能体）名下，
	// 工程模块承载「任务」对象、智能体模块承载「执行记录」，与项目侧（团队任务会话＝项目会话）对称；
	// 124 号 D11 的「同一会话两处出现」顾虑已随 REQ-662 工程树只挂任务不再成立。本开关保留给确实要
	// 排除任务会话的调用方（存量测试与显式 include_task_bound=false 的兼容口径）。团队任务会话照常显示；
	// 成员委派子会话（conversation_delegate.child）的可见性不在本开关范围、维持现状。
	ExcludeTaskBound bool
}

// ListConversations 按过滤条件列出对话。
func (s *Store) ListConversations(f ConversationFilter) ([]*Conversation, error) {
	q := `SELECT ` + convSelectCols + ` FROM conversation WHERE 1=1`
	var args []any
	if f.Scope != "" {
		q += ` AND scope = ?`
		args = append(args, f.Scope)
	}
	if f.AgentID != "" {
		q += ` AND agent_id = ?`
		args = append(args, f.AgentID)
	}
	if f.ProjectID != "" {
		q += ` AND project_id = ?`
		args = append(args, f.ProjectID)
	}
	if f.EngineeringID != "" {
		q += ` AND engineering_id = ?`
		args = append(args, f.EngineeringID)
	}
	if f.ExcludeTaskBound {
		q += ` AND NOT (scope = 'agent' AND task_id IS NOT NULL)`
	}
	q += ` ORDER BY updated_at DESC, id`
	rows, err := s.DB.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Conversation
	for rows.Next() {
		c, err := scanConversation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// GetConversation 按 ID 查询。
func (s *Store) GetConversation(id string) (*Conversation, error) {
	row := s.DB.QueryRow(`SELECT `+convSelectCols+` FROM conversation WHERE id = ?`, id)
	c, err := scanConversation(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return c, err
}

// CreateConversation 新建对话；校验 scope 与归属。
func (s *Store) CreateConversation(c *Conversation) (*Conversation, error) {
	if c.ID == "" {
		c.ID = NewID()
	}
	if c.Scope != "agent" && c.Scope != "project" {
		return nil, &HTTPError{Status: 400, Msg: "scope must be agent|project"}
	}
	// REQ-616-aa64/M424-aa64 §4.5-③（121 号 R3 后端小件③，原单树批 R5③ 并入）：直挂路径
	// default_agent_id 兜底——请求不带 agent_id 且带 engineering_id 时取 eng.DefaultAgentID
	// （写时复制同原则：显式请求参数优先；工程未设默认智能体或不存在→维持原 400 人话）。
	// 挂点与 inheritEngineeringDefaults 同函数；前端现状显式传参行为不变（API 直调者写入
	// default_agent_id 真正生效——120 号 E8 后端继承链不兜底缺口收口）。
	if c.Scope == "agent" && (c.AgentID == nil || *c.AgentID == "") && c.EngineeringID != nil && *c.EngineeringID != "" {
		if eng, werr := s.GetEngineering(*c.EngineeringID); werr == nil && eng.DefaultAgentID != "" {
			c.AgentID = &eng.DefaultAgentID
		}
	}
	if c.Scope == "agent" && (c.AgentID == nil || *c.AgentID == "") {
		return nil, &HTTPError{Status: 400, Msg: "agent_id required for scope=agent"}
	}
	if c.Scope == "project" && (c.ProjectID == nil || *c.ProjectID == "") {
		return nil, &HTTPError{Status: 400, Msg: "project_id required for scope=project"}
	}
	// REQ-548/M355：project_id/engineering_id 互斥校验（应用层补位——scope CHECK 不动 SQLite 无法
	// ALTER 实测坐实；本函数为唯一写入口，单点守卫覆盖）
	if c.ProjectID != nil && *c.ProjectID != "" && c.EngineeringID != nil && *c.EngineeringID != "" {
		return nil, &HTTPError{Status: 400, Msg: "project_id and engineering_id are mutually exclusive"}
	}
	if c.Title == "" {
		c.Title = "新对话"
	}
	if c.TopK == 0 {
		c.TopK = 4
	}
	// enable_skills：未指定时默认开启（前端 full-replace PUT 会显式携带）
	enableSkills := true
	if c.EnableSkills != nil {
		enableSkills = *c.EnableSkills
	}
	// tool_approval：nil → ""（列 NOT NULL DEFAULT ''；内部创建方如 agentd 不传该字段，
	// 显式 nil 插入会违反约束——10a 实测暴露）
	if c.ToolApproval == nil {
		empty := ""
		c.ToolApproval = &empty
	}
	// model_conn_id：nil → ""（REQ-291，同 tool_approval 口径；''=跟随智能体默认）
	if c.ModelConnID == nil {
		empty := ""
		c.ModelConnID = &empty
	}
	// context_mode：nil → ""（REQ-393/M189，同上口径；''=跟随 Agent 级）
	if c.ContextModeOverride == nil {
		empty := ""
		c.ContextModeOverride = &empty
	}
	// REQ-302/M106：会话伴生覆盖（恒非空；''=跟随智能体默认）
	compOID := c.CompanionOntologyID
	if compOID == nil {
		empty := ""
		compOID = &empty
	}
	c.CompanionOntologyID = compOID
	// REQ-548/M355：工程归属与创建时继承（写时复制——106 号 §三）。互斥通过后：
	// 工程不存在→400（FK 也会拒绝，显式人话）；KB/方案默认值在默认值填充段一次写入会话行，
	// 运行期装配链/recallKB 单库门禁/retrieval 事件契约零改动。优先级：请求显式参数 > 工程默认 > 零值
	// （前端建会话从不带 kb_id/profile——显式位为前向兼容，106 号 obj-6 如实标注）。
	// 方案存在性不在 store 层校验（runtime-manager 独立库）——失效走既有 ontology.unavailable 单次降级。
	if c.EngineeringID != nil && *c.EngineeringID != "" {
		eng, werr := s.GetEngineering(*c.EngineeringID)
		if werr != nil {
			return nil, &HTTPError{Status: 400, Msg: "engineering not found"}
		}
		s.inheritEngineeringDefaults(c, eng)
	}
	// REQ-550/M357：项目层继承转发（M2——项目无独立覆盖面，仅转发其归属工程的默认值）。
	// 合并序维持「会话>智能体>全局」零改动（106 号 §三：工程不插运行期合并链）；
	// 未归属项目（engineering_id 空）此段短路=存量路径逐字节不变。
	if c.Scope == "project" && c.ProjectID != nil && *c.ProjectID != "" {
		if p, perr := s.GetProject(*c.ProjectID); perr == nil && p.EngineeringID != "" {
			if eng, werr := s.GetEngineering(p.EngineeringID); werr == nil {
				s.inheritEngineeringDefaults(c, eng)
			}
			// 归属工程已删（SET NULL 竞态窗口）：静默回落零值——与未归属无异
		}
	}
	_, err := s.DB.Exec(`INSERT INTO conversation (`+convCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		c.ID, c.Scope, c.AgentID, c.ProjectID, c.EngineeringID, c.Title, c.KBID, boolInt(c.EnableKB), c.RuntimeProfileID, boolInt(c.OntologyEnabled), c.TopK, c.MinScore, now(), now(), boolInt(enableSkills), c.InterruptState, "", c.ToolApproval, c.ContextState, c.TodoJSON, c.ModelConnID, c.CompanionOntologyID, c.ContextModeOverride, idsJSON(c.RuntimeProfileIDs))
	if err != nil {
		return nil, err
	}
	return s.GetConversation(c.ID)
}

// UpdateConversation 更新标题与对话级配置（kb / 本体运行方案 / 技能开关 / 工具审批覆盖 / 模型覆盖）。
func (s *Store) UpdateConversation(c *Conversation) (*Conversation, error) {
	// enable_skills / tool_approval / model_conn_id 为 nil 时保留原值（COALESCE），非 nil 时覆盖
	var enableArg any
	if c.EnableSkills != nil {
		enableArg = boolInt(*c.EnableSkills)
	}
	var approvalArg any
	if c.ToolApproval != nil {
		approvalArg = *c.ToolApproval
	}
	var modelArg any
	if c.ModelConnID != nil {
		modelArg = *c.ModelConnID
	}
	// REQ-302/M106：会话伴生覆盖（*string 三态：nil=不改 | ''=清除覆盖跟随智能体默认 | 本体 ID=覆盖）
	var compArg any
	if c.CompanionOntologyID != nil {
		compArg = *c.CompanionOntologyID
	}
	// REQ-393/M189：会话级上下文预算档覆盖（*string 三态同上）
	var ctxModeArg any
	if c.ContextModeOverride != nil {
		ctxModeArg = *c.ContextModeOverride
	}
	// REQ-619/M427：本体方案多选（nil=不改 | []=显式清空 | 非空=覆盖集合）
	var idsArg any
	if c.RuntimeProfileIDs != nil {
		idsArg = idsJSON(c.RuntimeProfileIDs)
	}
	res, err := s.DB.Exec(`UPDATE conversation SET title=?,kb_id=?,enable_kb=?,runtime_profile_id=?,ontology_enabled=?,top_k=?,min_score=?,enable_skills=COALESCE(?,enable_skills),tool_approval=COALESCE(?,tool_approval),model_conn_id=COALESCE(?,model_conn_id),companion_ontology_id=COALESCE(?,companion_ontology_id),context_mode=COALESCE(?,context_mode),runtime_profile_ids=COALESCE(?,runtime_profile_ids),updated_at=? WHERE id=?`,
		c.Title, c.KBID, boolInt(c.EnableKB), c.RuntimeProfileID, boolInt(c.OntologyEnabled), c.TopK, c.MinScore, enableArg, approvalArg, modelArg, compArg, ctxModeArg, idsArg, now(), c.ID)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return s.GetConversation(c.ID)
}

// SetConversationAgent 改绑智能体会话的智能体（REQ-637-6740/M445-6740：待开始任务改负责人，已绑定的
// 执行会话随之改绑——后续运行由新负责人接续同一上下文）。仅作用于 scope=agent 的会话。
func (s *Store) SetConversationAgent(id, agentID string) error {
	cur, err := s.GetConversation(id)
	if err != nil {
		return err
	}
	if cur.Scope != "agent" {
		return &HTTPError{Status: 400, Msg: "conversation is not bound to an agent scope"}
	}
	_, err = s.DB.Exec(`UPDATE conversation SET agent_id=?,updated_at=? WHERE id=?`, agentID, now(), id)
	return err
}

// DeleteConversation 删除对话（级联消息与事件）。绑定任务的会话被删：任务侧 conversation_id 同步清空
// （REQ-637-6740——不留悬空指针；任务下次启动重建会话，历史随会话删除）。
func (s *Store) DeleteConversation(id string) error {
	res, err := s.DB.Exec(`DELETE FROM conversation WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if _, err := s.DB.Exec(`UPDATE task SET conversation_id='' WHERE conversation_id=?`, id); err != nil {
		return err
	}
	return nil
}

// SetConversationInterruptState 更新会话中断挂起状态（"" = 清除；M11 收尾中断恢复）。
// reason 为变更动因（REQ-224① 留痕；如 "interrupt:run_xxx" / "abandon" / "resume"）。
func (s *Store) SetConversationInterruptState(id, stateJSON, reason string) error {
	prev := s.conversationField(id, "interrupt_state")
	res, err := s.DB.Exec(`UPDATE conversation SET interrupt_state=?,updated_at=? WHERE id=?`, stateJSON, now(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	s.recordStateChange(id, "interrupt_state", prev, stateJSON, reason)
	return nil
}

// SetConversationPauseState pause 安全点挂起状态（REQ-558/M365；"" = 清除/unpause）。
// 走 recordStateChange 自动留痕（state_log 单源口径——验收①「state_log 有 pause_state 留痕」）。
func (s *Store) SetConversationPauseState(id, stateJSON, reason string) error {
	prev := s.conversationField(id, "pause_state")
	res, err := s.DB.Exec(`UPDATE conversation SET pause_state=?,updated_at=? WHERE id=?`, stateJSON, now(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	s.recordStateChange(id, "pause_state", prev, stateJSON, reason)
	return nil
}

// DeleteMessagesAfter 锚点之后消息截断（REQ-558 redo 消息锚点——anchor 之后按 created_at 删除；
// run_event 追加式不删，原过程可回看）。返回删除条数。
func (s *Store) DeleteMessagesAfter(convID, anchorMessageID string) (int64, error) {
	var createdAt string
	row := s.DB.QueryRow(`SELECT created_at FROM message WHERE id = ? AND conversation_id = ?`, anchorMessageID, convID)
	if err := row.Scan(&createdAt); err != nil {
		if err == sql.ErrNoRows {
			return 0, nil
		}
		return 0, err
	}
	res, err := s.DB.Exec(`DELETE FROM message WHERE conversation_id = ? AND created_at >= ? AND id != ?`, convID, createdAt, anchorMessageID)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// SaveConversationTodo 持久化 todo_write 任务清单（REQ-202/M38：模型自写进度，机器可读侧）。
// 归属运行未知（非运行期写入/存量调用方）——todo_run_id 保持原值。
func (s *Store) SaveConversationTodo(convID, todoJSON string) error {
	return s.saveConversationTodo(convID, todoJSON, nil)
}

// SaveConversationTodoRun 同 SaveConversationTodo 并记录写入它的运行（REQ-668-79d0/M478-79d0：
// 清单归属——新用户轮封存上一轮清单、任务交付卡分轮读取的依据）。
func (s *Store) SaveConversationTodoRun(convID, todoJSON, runID string) error {
	return s.saveConversationTodo(convID, todoJSON, &runID)
}

func (s *Store) saveConversationTodo(convID, todoJSON string, runID *string) error {
	prev := s.conversationField(convID, "todo_json")
	if _, err := s.DB.Exec(`UPDATE conversation SET todo_json=?,todo_run_id=COALESCE(?,todo_run_id),updated_at=? WHERE id=?`, todoJSON, runID, now(), convID); err != nil {
		return err
	}
	s.recordStateChange(convID, "todo_json", prev, todoJSON, "todo_write")
	return nil
}

// SaveContextState 持久化上下文压缩状态（REQ-201/M37：摘要+覆盖消息 ID；消息只追加，前缀状态长期有效）。
func (s *Store) SaveContextState(convID, stateJSON string) error {
	prev := s.conversationField(convID, "context_state")
	if _, err := s.DB.Exec(`UPDATE conversation SET context_state=?,updated_at=? WHERE id=?`, stateJSON, now(), convID); err != nil {
		return err
	}
	s.recordStateChange(convID, "context_state", prev, stateJSON, "context_compact")
	return nil
}

// conversationField 读会话单列原文（留痕 prev 快照用；列不存在/行不存在返回空）。
func (s *Store) conversationField(id, field string) string {
	var v string
	if err := s.DB.QueryRow(`SELECT `+field+` FROM conversation WHERE id = ?`, id).Scan(&v); err != nil {
		return ""
	}
	return v
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// SetConversationTitle 更新对话标题（REQ-136 对话自动命名：异步提炼后回写；手动改名走 UpdateConversation）。
func (s *Store) SetConversationTitle(id, title string) error {
	res, err := s.DB.Exec(`UPDATE conversation SET title=?,updated_at=? WHERE id=?`, title, now(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// inheritEngineeringDefaults REQ-548/M355+REQ-550/M357：创建时继承工程默认值（写时复制）——
// KBID/RuntimeProfileID 为 nil 时由工程默认填充（默认库本地存在性校验，失效静默回落零值；
// 方案存在性不在 store 层校验，失效走 ontology.unavailable 降级）。显式参数优先。
func (s *Store) inheritEngineeringDefaults(c *Conversation, eng *Engineering) {
	if c.KBID == nil && eng.DefaultKBID != "" {
		if _, kerr := s.GetKnowledgeBase(eng.DefaultKBID); kerr == nil {
			c.KBID = &eng.DefaultKBID
			c.EnableKB = true // 默认库继承即启用召回（否则默认库无意义）；建后 chip 关闭走 patchConv 正常关闭
		}
		// 默认库已删（config 列无 FK）：静默回落零值——与手动新建无异（106 号降级口径）
	}
	if c.RuntimeProfileID == nil && eng.DefaultProfileID != "" {
		c.RuntimeProfileID = &eng.DefaultProfileID
		c.OntologyEnabled = true
	}
}
