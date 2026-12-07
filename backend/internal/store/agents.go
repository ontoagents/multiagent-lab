package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

func scanAgent(row interface{ Scan(...any) error }) (*Agent, error) {
	var a Agent
	var tools, skills, mcp, mcpServe, connectors, hooksJSON string
	var modelConn sql.NullString
	var temp sql.NullFloat64
	var maxTok sql.NullInt64
	var sandboxCPUs sql.NullFloat64
	var isBuiltin int
	var ontoOpsInt int
	var delegateAsyncInt int
	var hostExecInt int
	var externalFSInt int
	var useBasePromptInt int
	var approvalExempt string
	var failoverJSON string
	err := row.Scan(&a.ID, &a.Name, &a.Description, &a.Instruction, &modelConn, &temp, &maxTok,
		&a.MaxIteration, &a.DelegateTimeoutSeconds, &tools, &skills, &mcp, &a.RuntimeBackend, &a.InferenceBackend, &a.LogoURL, &a.ToolApproval, &mcpServe, &a.SandboxMemory, &sandboxCPUs, &a.CompanionOntologyID,
		&a.CompanionExtractHint, &a.CompanionExtractConnID, &a.CompanionAutoThreshold, &a.CompanionExtractCfg, &a.ContextMode, &a.CompactPolicy, &a.WorkDir, &a.VerifyCommand, &approvalExempt, &a.ApprovalTimeoutHours, &isBuiltin, &a.CreatedAt, &a.UpdatedAt, &connectors, &hooksJSON, &a.OnchatMode, &ontoOpsInt, &failoverJSON, &delegateAsyncInt, &hostExecInt, &useBasePromptInt, &externalFSInt)
	a.IsBuiltin = isBuiltin == 1
	a.OntoOps = ontoOpsInt == 1
	a.DelegateAsync = delegateAsyncInt == 1
	a.HostExec = hostExecInt == 1
	a.ExternalFSAcccess = externalFSInt == 1
	if useBasePromptInt == 1 {
		one := true
		a.UseBasePrompt = &one
	} else {
		zero := false
		a.UseBasePrompt = &zero
	}
	if err != nil {
		return nil, err
	}
	if modelConn.Valid {
		a.ModelConnID = &modelConn.String
	}
	if temp.Valid {
		a.Temperature = &temp.Float64
	}
	if maxTok.Valid {
		v := int(maxTok.Int64)
		a.MaxTokens = &v
	}
	_ = json.Unmarshal([]byte(tools), &a.Tools)
	_ = json.Unmarshal([]byte(skills), &a.Skills)
	_ = json.Unmarshal([]byte(mcp), &a.MCPServers)
	_ = json.Unmarshal([]byte(mcpServe), &a.McpServe)
	// REQ-214/M46：连接器引用（实例 id 数组）
	_ = json.Unmarshal([]byte(approvalExempt), &a.ApprovalExempt)
	if a.ApprovalExempt == nil {
		a.ApprovalExempt = []string{}
	}
	_ = json.Unmarshal([]byte(connectors), &a.Connectors)
	// REQ-232/M59：agent 级 hooks 配置（空列=零值全默认）
	_ = json.Unmarshal([]byte(hooksJSON), &a.Hooks)
	if sandboxCPUs.Valid {
		a.SandboxCPUs = sandboxCPUs.Float64
	}
	// REQ-216：伴生开关退役为派生——绑定非空即开启（旧消费方读 companion_ontology 零破坏）
	a.CompanionOntology = a.CompanionOntologyID != ""
	if a.Tools == nil {
		a.Tools = []string{}
	}
	if a.Skills == nil {
		a.Skills = []string{}
	}
	if a.MCPServers == nil {
		a.MCPServers = []MCPServer{}
	}
	if a.Connectors == nil {
		a.Connectors = []string{}
	}
	// REQ-452/M248：备援模型连接清单（空列=不启用故障转移）
	_ = json.Unmarshal([]byte(failoverJSON), &a.ModelFailoverConnIDs)
	if a.ModelFailoverConnIDs == nil {
		a.ModelFailoverConnIDs = []string{}
	}
	return &a, nil
}

const agentCols = `id,name,description,instruction,model_conn_id,temperature,max_tokens,max_iteration,delegate_timeout_seconds,tools,skills,mcp_servers,runtime_backend,inference_backend,logo_url,tool_approval,mcp_serve,sandbox_memory,sandbox_cpus,companion_ontology_id,companion_extract_hint,companion_extract_conn_id,companion_auto_threshold,companion_extract_cfg,context_mode,compact_policy,work_dir,verify_command,approval_exempt,approval_timeout_hours,is_builtin,created_at,updated_at,connectors,hooks_json,onchat_mode,onto_ops,model_failover_conn_ids,delegate_async,host_exec,use_base_prompt,external_fs_access`

// ListAgents 返回全部 Agent（按创建时间升序）。
func (s *Store) ListAgents() ([]*Agent, error) {
	rows, err := s.DB.Query(`SELECT ` + agentCols + ` FROM agent ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Agent
	for rows.Next() {
		a, err := scanAgent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// GetAgent 按 ID 查询。
func (s *Store) GetAgent(id string) (*Agent, error) {
	row := s.DB.QueryRow(`SELECT `+agentCols+` FROM agent WHERE id = ?`, id)
	a, err := scanAgent(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return a, err
}

// CreateAgent 新建；名称唯一冲突返回 ErrConflict。
func (s *Store) CreateAgent(a *Agent) (*Agent, error) {
	if a.ID == "" {
		a.ID = NewID()
	}
	tools, _ := json.Marshal(a.Tools)
	skills, _ := json.Marshal(a.Skills)
	mcp, _ := json.Marshal(a.MCPServers)
	mcpServeJSON, _ := json.Marshal(a.McpServe)
	connectorsJSON, _ := json.Marshal(a.Connectors)
	// 显式列清单（不含 is_builtin——用户创建恒非内置；内置行仅由迁移 seed）
	const createCols = `id,name,description,instruction,model_conn_id,temperature,max_tokens,max_iteration,delegate_timeout_seconds,tools,skills,mcp_servers,runtime_backend,inference_backend,logo_url,tool_approval,mcp_serve,sandbox_memory,sandbox_cpus,companion_ontology_id,companion_extract_hint,companion_extract_conn_id,companion_auto_threshold,companion_extract_cfg,context_mode,compact_policy,work_dir,verify_command,approval_exempt,approval_timeout_hours,connectors,hooks_json,onchat_mode,onto_ops,model_failover_conn_ids,delegate_async,host_exec,use_base_prompt,external_fs_access,created_at,updated_at`
	approvalExemptJSON, _ := json.Marshal(a.ApprovalExempt)
	hooksJSON, _ := json.Marshal(a.Hooks)
	failoverJSON, _ := json.Marshal(a.ModelFailoverConnIDs)
	// REQ-630-041f：占位符按列数程序化生成（41 列=40 逗号+1）——手工计 ? 曾致错位
	_, err := s.DB.Exec(`INSERT INTO agent (`+createCols+`) VALUES (`+strings.Repeat("?,", 40)+"?"+`)`,
		a.ID, a.Name, a.Description, a.Instruction, a.ModelConnID, a.Temperature, a.MaxTokens,
		a.MaxIteration, a.DelegateTimeoutSeconds, string(tools), string(skills), string(mcp), a.RuntimeBackend, a.InferenceBackend, a.LogoURL, a.ToolApproval, string(mcpServeJSON), a.SandboxMemory, a.SandboxCPUs, a.CompanionOntologyID, a.CompanionExtractHint, a.CompanionExtractConnID, a.CompanionAutoThreshold, a.CompanionExtractCfg, a.ContextMode, a.CompactPolicy, a.WorkDir, a.VerifyCommand, string(approvalExemptJSON), a.ApprovalTimeoutHours, string(connectorsJSON), string(hooksJSON), a.OnchatMode, boolToInt(a.OntoOps), string(failoverJSON), boolToInt(a.DelegateAsync), boolToInt(a.HostExec), derefBasePrompt(a.UseBasePrompt), boolToInt(a.ExternalFSAcccess), now(), now())
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, ErrConflict
		}
		return nil, err
	}
	return s.GetAgent(a.ID)
}

// UpdateAgent 全量更新（字段以传入值为准）。
func (s *Store) UpdateAgent(a *Agent) (*Agent, error) {
	tools, _ := json.Marshal(a.Tools)
	skills, _ := json.Marshal(a.Skills)
	mcp, _ := json.Marshal(a.MCPServers)
	mcpServeJSON, _ := json.Marshal(a.McpServe)
	connectorsJSON, _ := json.Marshal(a.Connectors)
	approvalExemptJSON2, _ := json.Marshal(a.ApprovalExempt)
	hooksJSON2, _ := json.Marshal(a.Hooks)
	failoverJSON2, _ := json.Marshal(a.ModelFailoverConnIDs)
	res, err := s.DB.Exec(`UPDATE agent SET name=?,description=?,instruction=?,model_conn_id=?,temperature=?,max_tokens=?,max_iteration=?,delegate_timeout_seconds=?,tools=?,skills=?,mcp_servers=?,runtime_backend=?,inference_backend=?,logo_url=?,tool_approval=?,mcp_serve=?,sandbox_memory=?,sandbox_cpus=?,companion_ontology_id=?,companion_extract_hint=?,companion_extract_conn_id=?,companion_auto_threshold=?,companion_extract_cfg=?,context_mode=?,compact_policy=?,work_dir=?,verify_command=?,approval_exempt=?,approval_timeout_hours=?,connectors=?,hooks_json=?,onchat_mode=?,onto_ops=?,model_failover_conn_ids=?,delegate_async=?,host_exec=?,use_base_prompt=?,external_fs_access=?,updated_at=? WHERE id=?`,
		a.Name, a.Description, a.Instruction, a.ModelConnID, a.Temperature, a.MaxTokens,
		a.MaxIteration, a.DelegateTimeoutSeconds, string(tools), string(skills), string(mcp), a.RuntimeBackend, a.InferenceBackend, a.LogoURL, a.ToolApproval, string(mcpServeJSON), a.SandboxMemory, a.SandboxCPUs, a.CompanionOntologyID, a.CompanionExtractHint, a.CompanionExtractConnID, a.CompanionAutoThreshold, a.CompanionExtractCfg, a.ContextMode, a.CompactPolicy, a.WorkDir, a.VerifyCommand, string(approvalExemptJSON2), a.ApprovalTimeoutHours, string(connectorsJSON), string(hooksJSON2), a.OnchatMode, boolToInt(a.OntoOps), string(failoverJSON2), boolToInt(a.DelegateAsync), boolToInt(a.HostExec), derefBasePrompt(a.UseBasePrompt), boolToInt(a.ExternalFSAcccess), now(), a.ID)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, ErrConflict
		}
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return s.GetAgent(a.ID)
}

// DeleteAgent 删除（级联 conversation/project_agent）。
func (s *Store) DeleteAgent(id string) error {
	res, err := s.DB.Exec(`DELETE FROM agent WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ---- project_agent ----

// SetProjectAgents 全量重设项目成员（role: coordinator/member）。
func (s *Store) SetProjectAgents(projectID string, members []ProjectMember) error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	if _, err := tx.Exec(`DELETE FROM project_agent WHERE project_id = ?`, projectID); err != nil {
		return err
	}
	for _, m := range members {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO project_agent (project_id, agent_id, role) VALUES (?,?,?)`,
			projectID, m.AgentID, m.Role); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ProjectMember 项目成员。
type ProjectMember struct {
	AgentID string `json:"agent_id"`
	Role    string `json:"role"` // coordinator | member
}

// ListProjectAgents 返回项目成员。
func (s *Store) ListProjectAgents(projectID string) ([]ProjectMember, error) {
	rows, err := s.DB.Query(`SELECT agent_id, role FROM project_agent WHERE project_id = ? ORDER BY agent_id`, projectID) // 稳定序：工作流节点拓扑（REQ-205）与快照可复现依赖
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ProjectMember
	for rows.Next() {
		var m ProjectMember
		if err := rows.Scan(&m.AgentID, &m.Role); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// CountAgentsUsingConn 统计引用某模型连接的 Agent 数（引用保护提示用）。
func (s *Store) CountAgentsUsingConn(connID string) (int, error) {
	var n int
	err := s.DB.QueryRow(`SELECT COUNT(*) FROM agent WHERE model_conn_id = ?`, connID).Scan(&n)
	return n, err
}

// boolToInt SQLite 无原生 bool，用 0/1 整型承载。
func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// derefBasePrompt REQ-632-98e1/M440：use_base_prompt 三态缺省——nil/true=开（1），false=关（0）。
// API create/update 字段缺省不得落为关闭（迁移 093 默认 1 的行为对齐）。
func derefBasePrompt(v *bool) int {
	if v == nil || *v {
		return 1
	}
	return 0
}
