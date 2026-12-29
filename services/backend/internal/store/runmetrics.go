package store

import (
	"database/sql"
	"encoding/json"
	"strings"
	"time"
)

// ---------------------------------------------------------------------------
// REQ-557/M364 多智能体协作过程账本（结构化协作批 P1；107 号 §八）——
// run 级指标派生聚合：数据全部从既有 run_event 事件流派生（零新增事件类型/零迁移/D-O5），
// 与 agenteval 离线评测互补（指标记账、评测打分——数据源与口径互不混用）。
// 三出料：参与度（token/工具调用/在位时长）/介入频次（审批·挂起·插话·拦截·抢占计数+决议比）/
// 阶段耗时（成员在位区间+工作流节点区间——纯派生不加事件）。
// ---------------------------------------------------------------------------

// AgentParticipation 单成员参与度（token 归因沿 usage_by_agent 发射点口径；在位时长=enter/exit 差）。
type AgentParticipation struct {
	Agent        string `json:"agent"`
	TotalTokens  int    `json:"total_tokens"`
	ToolCalls    int    `json:"tool_calls"`
	DurationMS   int64  `json:"duration_ms"` // 成员在位时长（root=run 全程；成员=enter/exit 对差；未闭合计到 run 末事件）
}

// RunInterventions 介入频次（口径=approval.request+run.interrupted〔kind 分列〕+steer.pushed+
// hook.denied+run.preempted 计数；granted/denied 决议结构比；委派沿 subagent.delegate phase 分布）。
// ApprovalRequests 是审批请求总数：工具审批走 interrupt 挂起（run.interrupted kind=approval，不发
// approval.request——该事件只在外部运行时权限转审批路径上发），两条路径都计入，避免「批准 2 / 请求 0」。
type RunInterventions struct {
	ApprovalRequests int            `json:"approval_requests"`
	ApprovalGranted  int            `json:"approval_granted"`
	ApprovalDenied   int            `json:"approval_denied"`
	InterruptedBy    map[string]int `json:"interrupted_by_kind,omitempty"` // ask_human|approval|conflict
	SteerPushed      int            `json:"steer_pushed"`
	HookDenied       int            `json:"hook_denied"`
	Preempted        int            `json:"run_preempted"`
	DelegatePhases   map[string]int `json:"delegate_phases,omitempty"` // started|completed|failed|stopped|steered
	DelegateSuccess  float64        `json:"delegate_success_rate,omitempty"`
}

// RunPhases 阶段耗时（纯派生）。
type RunPhases struct {
	ElapsedMS      int64             `json:"elapsed_ms"`                  // run.finished elapsed_ms
	AgentSpans     []PhaseSpan       `json:"agent_spans,omitempty"`       // 成员在位区间
	WorkflowNodes  []PhaseSpan       `json:"workflow_nodes,omitempty"`    // 工作流节点区间（started/completed 差）
}

// PhaseSpan 单区间。
type PhaseSpan struct {
	Name       string `json:"name"`
	DurationMS int64  `json:"duration_ms"`
	Open       bool   `json:"open,omitempty"` // 未闭合（开始无完成）——如实标注
}

// RunMetrics 单 run 过程账本三出料。
type RunMetrics struct {
	RunID         string               `json:"run_id"`
	ConversationID string              `json:"conversation_id,omitempty"`
	EventCount    int                  `json:"event_count"`
	Participation []AgentParticipation `json:"participation"`
	Interventions RunInterventions     `json:"interventions"`
	Phases        RunPhases            `json:"phases"`
}

func scanRunEventsByRun(runID string, s *Store) ([]*RunEvent, error) {
	rows, err := s.DB.Query(`SELECT id,conversation_id,run_id,type,data,created_at,COALESCE(schema_version,1) FROM run_event WHERE run_id = ? ORDER BY created_at, id`, runID)
	if err != nil {
		return nil, err
	}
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

// RunMetrics 派生单 run 过程账本（无事件返回 nil——诚实空态）。取数与派生分两步（REQ-657-2230）：
// 派生是纯函数 DeriveRunMetrics，父任务级的合并事件与单 run 指标共用同一份口径。
func (s *Store) RunMetrics(runID string) (*RunMetrics, error) {
	evs, err := scanRunEventsByRun(runID, s)
	if err != nil {
		return nil, err
	}
	return DeriveRunMetrics(runID, evs), nil
}

// DeriveRunMetrics 对一组时间正序的事件做过程账本派生（纯函数；REQ-657-2230/M465-2230）。单 run 指标与
// 父任务级的合并事件共用：合并流里多个运行交错，成员在位区间与工作流节点按 run_id 分桶——区间只在所属
// 运行的 run.finished 处闭合、耗时按运行取值后相加，单个运行的结果与拆分前逐项相同。runID 只作回执标识
// （合并视图传空，此时同名工作流节点的区间合并为一条）。无事件返回 nil。
func DeriveRunMetrics(runID string, evs []*RunEvent) *RunMetrics {
	if len(evs) == 0 {
		return nil
	}
	m := &RunMetrics{RunID: runID, EventCount: len(evs)}
	partByAgent := map[string]*AgentParticipation{}
	partOf := func(name string) *AgentParticipation {
		p := partByAgent[name]
		if p == nil {
			p = &AgentParticipation{Agent: name}
			partByAgent[name] = p
		}
		return p
	}
	agentOf := func(e *RunEvent) string {
		var d struct {
			Agent string `json:"agent"`
		}
		if json.Unmarshal([]byte(e.Data), &d) == nil && d.Agent != "" {
			return d.Agent
		}
		return ""
	}
	enterAt := map[string]map[string]string{} // 运行 → 成员 → enter 时间（未闭合计到所属运行末尾）
	// 工作流节点区间（运行内按节点名配对）
	nodeStart := map[string]string{}
	nodeOpen := map[string]bool{}
	nodeOrder := []string{}
	elapsedByRun := map[string]int64{}

	for _, e := range evs {
		if m.ConversationID == "" {
			m.ConversationID = e.ConversationID
		}
		var d map[string]any
		_ = json.Unmarshal([]byte(e.Data), &d)
		numOf := func(k string) float64 { v, _ := d[k].(float64); return v }
		strOf := func(k string) string { v, _ := d[k].(string); return v }

		switch e.Type {
		case "run.finished":
			elapsedByRun[e.RunID] = int64(numOf("elapsed_ms"))
			// usage_by_agent 参与度 token（发射点归因口径单源——前端不复算）
			if arr, ok := d["usage_by_agent"].([]any); ok {
				for _, it := range arr {
					o, _ := it.(map[string]any)
					name, _ := o["agent"].(string)
					tok, _ := o["total_tokens"].(float64)
					if name == "" {
						continue
					}
					partOf(name).TotalTokens += int(tok)
				}
			}
			// 未闭合成员在位计到所属运行的末尾
			for name, at := range enterAt[e.RunID] {
				if p := partByAgent[name]; p != nil {
					p.DurationMS += msBetween(at, e.CreatedAt)
				}
			}
			delete(enterAt, e.RunID)
		case "tool.call":
			if a := agentOf(e); a != "" {
				partOf(a).ToolCalls++
			}
		case "subagent.enter":
			if name := strOf("agent"); name != "" {
				if enterAt[e.RunID] == nil {
					enterAt[e.RunID] = map[string]string{}
				}
				enterAt[e.RunID][name] = e.CreatedAt
			}
		case "subagent.exit":
			name := strOf("agent")
			if at, ok := enterAt[e.RunID][name]; ok {
				partOf(name).DurationMS += msBetween(at, e.CreatedAt)
				delete(enterAt[e.RunID], name)
			}
		case "approval.request":
			m.Interventions.ApprovalRequests++
		case "approval.granted":
			m.Interventions.ApprovalGranted++
		case "approval.denied":
			m.Interventions.ApprovalDenied++
		case "run.interrupted":
			kind := strOf("kind")
			if kind == "" {
				kind = "unknown"
			}
			if m.Interventions.InterruptedBy == nil {
				m.Interventions.InterruptedBy = map[string]int{}
			}
			m.Interventions.InterruptedBy[kind]++
			if kind == "approval" {
				m.Interventions.ApprovalRequests++ // 工具审批挂起＝一次审批请求（与 approval.request 路径互斥不重叠）
			}
		case "steer.pushed":
			m.Interventions.SteerPushed++
		case "hook.denied":
			m.Interventions.HookDenied++
		case "run.preempted":
			m.Interventions.Preempted++
		case "subagent.delegate":
			ph := strOf("phase")
			if ph == "" {
				ph = "started"
			}
			if m.Interventions.DelegatePhases == nil {
				m.Interventions.DelegatePhases = map[string]int{}
			}
			m.Interventions.DelegatePhases[ph]++
		case "workflow.node":
			name := strOf("node")
			ph := strOf("phase")
			key := e.RunID + "\x00" + name // started/completed 同名配对
			if ph == "started" {
				if _, seen := nodeStart[key]; !seen {
					nodeOrder = append(nodeOrder, key)
				}
				nodeStart[key] = e.CreatedAt
				nodeOpen[key] = true
			} else if ph == "completed" {
				if at, ok := nodeStart[key]; ok {
					m.Phases.WorkflowNodes = append(m.Phases.WorkflowNodes, PhaseSpan{Name: name, DurationMS: msBetween(at, e.CreatedAt)})
					delete(nodeStart, key)
					nodeOpen[key] = false
				}
			}
		}
	}
	// 收尾：仍在位的成员区间（enter 无 exit——计到末事件）
	last := evs[len(evs)-1]
	for _, spans := range enterAt {
		for name, at := range spans {
			partOf(name).DurationMS += msBetween(at, last.CreatedAt)
		}
	}
	// 未闭合工作流节点（started 无 completed——Open 如实标注）
	for _, key := range nodeOrder {
		if nodeOpen[key] {
			name := key[strings.IndexByte(key, 0)+1:]
			m.Phases.WorkflowNodes = append(m.Phases.WorkflowNodes, PhaseSpan{Name: name, DurationMS: msBetween(nodeStart[key], last.CreatedAt), Open: true})
		}
	}
	for _, v := range elapsedByRun {
		m.Phases.ElapsedMS += v
	}
	if runID == "" {
		m.Phases.WorkflowNodes = foldPhaseSpans(m.Phases.WorkflowNodes)
	}
	// 委派成功率
	if m.Interventions.DelegatePhases != nil {
		done := m.Interventions.DelegatePhases["completed"]
		fail := m.Interventions.DelegatePhases["failed"]
		if done+fail > 0 {
			m.Interventions.DelegateSuccess = float64(done) / float64(done+fail)
		}
	}
	// 参与度输出（token 降序，同 token 按成员名——输出次序确定）
	for _, p := range partByAgent {
		m.Participation = append(m.Participation, *p)
	}
	for i := 1; i < len(m.Participation); i++ {
		for j := i; j > 0 && beforeParticipant(m.Participation[j], m.Participation[j-1]); j-- {
			m.Participation[j], m.Participation[j-1] = m.Participation[j-1], m.Participation[j]
		}
	}
	return m
}

// beforeParticipant 参与度排序键：token 多的在前，同 token 按成员名。
func beforeParticipant(a, b AgentParticipation) bool {
	if a.TotalTokens != b.TotalTokens {
		return a.TotalTokens > b.TotalTokens
	}
	return a.Agent < b.Agent
}

// foldPhaseSpans 合并视图的区间归并：同名区间时长相加，任一未闭合即标未闭合（次序沿首次出现）。
func foldPhaseSpans(spans []PhaseSpan) []PhaseSpan {
	idx := map[string]int{}
	out := make([]PhaseSpan, 0, len(spans))
	for _, sp := range spans {
		if i, ok := idx[sp.Name]; ok {
			out[i].DurationMS += sp.DurationMS
			out[i].Open = out[i].Open || sp.Open
			continue
		}
		idx[sp.Name] = len(out)
		out = append(out, sp)
	}
	return out
}

// msBetween 两个时间戳的差值毫秒（解析失败按 0——诚实不计）。
func msBetween(a, b string) int64 {
	ta, err1 := parseTimePtr(a)
	tb, err2 := parseTimePtr(b)
	if err1 != nil || err2 != nil {
		return 0
	}
	d := tb.Sub(ta).Milliseconds()
	if d < 0 {
		return 0
	}
	return d
}

// MemberUsage 成员维度聚合行（group_by=member——数据源=run.finished.usage_by_agent）。
type MemberUsage struct {
	Member       string `json:"member"`
	Runs         int    `json:"runs"`
	TotalTokens  int    `json:"total_tokens"`
}

// MemberUsageStats 按「过程账本成员」聚合（107 号 §8.3 group_by=member——与既有 agent 维度
// 〔会话归属智能体〕正交：member=run 内成员（含委派子成员），agent=发起 run 的智能体）。
func (s *Store) MemberUsageStats(rng UsageRange) ([]*MemberUsage, error) {
	// run.finished 的 usage_by_agent 在事件 data JSON 内——SQLite 无 JSON1 保证，应用层聚合
	rows, err := s.DB.Query(`SELECT data, created_at FROM run_event WHERE type='run.finished' ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	agg := map[string]*MemberUsage{}
	for rows.Next() {
		var data, createdAt sql.NullString
		if err := rows.Scan(&data, &createdAt); err != nil {
			return nil, err
		}
		day := createdAt.String
		if len(day) > 10 {
			day = day[:10]
		}
		if rng.From != "" && day < rng.From {
			continue
		}
		if rng.To != "" && day > rng.To {
			continue
		}
		var d struct {
			UsageByAgent []struct {
				Agent       string `json:"agent"`
				TotalTokens int    `json:"total_tokens"`
			} `json:"usage_by_agent"`
		}
		if json.Unmarshal([]byte(data.String), &d) != nil {
			continue
		}
		seen := map[string]bool{}
		for _, a := range d.UsageByAgent {
			if a.Agent == "" {
				continue
			}
			m := agg[a.Agent]
			if m == nil {
				m = &MemberUsage{Member: a.Agent}
				agg[a.Agent] = m
			}
			m.TotalTokens += a.TotalTokens
			if !seen[a.Agent] {
				m.Runs++
				seen[a.Agent] = true
			}
		}
	}
	out := make([]*MemberUsage, 0, len(agg))
	for _, m := range agg {
		out = append(out, m)
	}
	// token 降序
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].TotalTokens > out[j-1].TotalTokens; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out, nil
}

// parseTimePtr 时间戳宽容解析：run_event 的 created_at 由驱动按 Go 默认形态落库（"2006-01-02 15:04:05.999999999 -0700 MST"），
// 测试数据与外部载荷多是 RFC3339——两种都认（此前只认 RFC3339，库内时间戳解析失败被当成 0，在位时长与
// 节点耗时恒为 0；REQ-657 随过程视图修正）。
func parseTimePtr(v string) (time.Time, error) {
	v = strings.TrimSpace(v)
	var lastErr error
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999 -0700 MST", "2006-01-02 15:04:05.999999999 -0700"} {
		t, err := time.Parse(layout, v)
		if err == nil {
			return t, nil
		}
		lastErr = err
	}
	return time.Time{}, lastErr
}
