// 消费域横切：本体消费度量——ontology.cited 落库与 ontology.hit 记录（runConsumer 检测调用）。REQ-676-ff89/M486-ff89 分域归位：自 runner.go 语句逐字搬移，零行为变更。
package chat

import (
	"encoding/json"
	"log"
	"strings"

	"github.com/cloudwego/eino/schema"

	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// RecordOntologyCited REQ-530/M337（P13①）：本体消费 cited 归因收尾——最终 assistant 消息
// 对该 run 的 ontology_hit 逐条 containment 判定（companion.RecordHits 同族口径），
// 「调用了工具」深化为「答案用了该结果」；白挂载（零调用）经 OntologyRunGroups/审计面可见。
// SSE handler 与 A2A.RunFunc 收尾旁路调用（落库失败静默——度量旁路不阻断主链）。
func (s *Service) RecordOntologyCited(convID, runID, assistantMessageID string) {
	if s == nil || s.Store == nil || assistantMessageID == "" {
		return
	}
	msgs, err := s.Store.ListMessages(convID)
	if err != nil {
		return
	}
	for _, m := range msgs {
		if m.ID == assistantMessageID {
			s.Store.UpdateOntologyHitsCited(convID, runID, m.Content)
			return
		}
	}
}

// recordOntologyHit REQ-224 H10（60 号搭车件）：本体消费贡献度量——onto_* facade 工具
// tool.result 到达时，从配对 tool.call 入参抽取 ontology_id 与目标（概念/实例名/SPARQL 首段），
// 落 ontology_hit 表 + 发 ontology.hit 事件（companion.hit 先例推广；最小消费信号非深度归因）。
// 命中口径=工具调用发生（ok 标记结果错误），不含「回答是否用了该结果」的深度归因。
func (s *Service) recordOntologyHit(rc *runConsumer, conv *store.Conversation, runID string, msg *schema.Message, emit EmitFn) {
	if s == nil || s.Store == nil || msg == nil {
		return
	}
	ok := msg.Content == "" || (!strings.Contains(msg.Content, "ONTOLOGY_SERVICE_UNAVAILABLE") && !strings.Contains(msg.Content, "TOOL_RESULT_ERROR"))
	var argsJSON string
	if msg.ToolCallID != "" && rc != nil && rc.toolCallArg != nil {
		argsJSON = rc.toolCallArg[msg.ToolCallID]
		delete(rc.toolCallArg, msg.ToolCallID)
	}
	var args struct {
		OntologyID string `json:"ontology_id"`
		Name       string `json:"name"`
		Concept    string `json:"concept"`
		Query      string `json:"query"`
	}
	_ = json.Unmarshal([]byte(argsJSON), &args)
	if args.OntologyID == "" {
		return // 无本体归属（异常入参）不记——度量按本体聚合
	}
	target := args.Name
	if target == "" {
		target = args.Concept
	}
	if target == "" && args.Query != "" {
		target = truncateRunes(args.Query, 80)
		if strings.HasSuffix(target, "…[截断]") {
			target = strings.TrimSuffix(target, "[截断]")
		}
	}
	// REQ-482/M282：方案归因——facade 工具结果 JSON 的 profile_id（组作用域 scope 块）透出
	// 落行；非 JSON/无字段静默跳过（存量形状兼容）。
	var resScope struct {
		ProfileID string `json:"profile_id"`
	}
	if msg.Content != "" {
		_ = json.Unmarshal([]byte(msg.Content), &resScope)
	}
	h := &store.OntologyHit{
		OntologyID: args.OntologyID, ConversationID: conv.ID, RunID: runID,
		ProfileID: resScope.ProfileID,
		Tool:      msg.ToolName, Target: target, OK: ok,
	}
	if err := s.Store.InsertOntologyHit(h); err != nil {
		log.Printf("[ontology.hit] 落库失败: %v", err)
		return
	}
	data, _ := json.Marshal(map[string]any{
		"ontology_id": h.OntologyID, "tool": h.Tool, "target": h.Target, "ok": h.OK,
		"profile_id": h.ProfileID,
	})
	s.emitAndRecord(rc.ctx, conv, runID, newEvent("ontology.hit", runID, json.RawMessage(data)), emit)
}
