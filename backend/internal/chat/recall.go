// Context 域：召回 Provider 链——kb/companion/memory 有序注入（REQ-201 A4）、注入落库（REQ-516）、注入源中文标签（REQ-576）；外部注册源见 retriever.go。REQ-676-ff89/M486-ff89 分域归位：自 runner.go 语句逐字搬移，零行为变更。
package chat

import (
	"context"
	"fmt"
	"strings"

	"github.com/cloudwego/eino/schema"

	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// messagesChars REQ-311 A6：消息序列内容字符量（Content + 工具调用名与参数），上下文账单口径。
func messagesChars(msgs []*schema.Message) int {
	n := 0
	for _, m := range msgs {
		n += len([]rune(m.Content))
		for _, tc := range m.ToolCalls {
			n += len([]rune(tc.Function.Name)) + len([]rune(tc.Function.Arguments))
		}
	}
	return n
}

// contextModeLabel REQ-311 A6：预算档位人话标签（空值归一标准档，与 ContextBudget 同口径）。
func contextModeLabel(mode string) string {
	switch mode {
	case ContextModeCompact:
		return "compact"
	case ContextModeFull:
		return "full"
	default:
		return "standard"
	}
}

// RecallProvider 上下文准入 Provider（REQ-201 A4）：按对话/智能体/本轮输入检索外部知识并注入 System 消息；
// 实现须「失败降级不阻断」（retrieval / run.warning 事件自透明）。未来第三方来源注册进 recallChain。
type RecallProvider func(ctx context.Context, conv *store.Conversation, agent *store.Agent, runID, input string, histMsgs []*schema.Message, emit EmitFn) []*schema.Message

// recallChain REQ-201 A4：上下文准入链（替代 runOnce 内的硬编码追加顺序）。
// REQ-551/M358：工程记忆召回源并入（chat→memory 包环约束下经 store 直读 accepted 行）。
func (s *Service) recallChain() []RecallProvider {
	return []RecallProvider{s.recallKB, s.recallCompanion, s.recallMemory}
}

// recallMemory 工程记忆召回源（REQ-551/M358）：会话有工程归属（直挂 engineering_id 或项目
// 归属转发）且存在已入记忆时，注入为 System 消息（跨会话个人记忆——显式确认文本，非黑箱）。
// 与伴生/KB 同口径：失败/空命中降级不阻断；retrieval 事件带 source=memory（过程可观测）。
// 注入落库沿 REQ-516 persistRecallInjections（runOnce 链路对 chain 增量统一持久化）。
func (s *Service) recallMemory(ctx context.Context, conv *store.Conversation, agent *store.Agent, runID, input string, histMsgs []*schema.Message, emit EmitFn) []*schema.Message {
	if conv == nil || s.Store == nil {
		return histMsgs
	}
	engID := ""
	if conv.EngineeringID != nil && *conv.EngineeringID != "" {
		engID = *conv.EngineeringID
	} else if conv.Scope == "project" && conv.ProjectID != nil && *conv.ProjectID != "" {
		if p, err := s.Store.GetProject(*conv.ProjectID); err == nil {
			engID = p.EngineeringID
		}
	}
	if engID == "" {
		return histMsgs
	}
	mems, err := s.Store.AcceptedMemories(engID)
	if err != nil {
		s.emitAndRecord(ctx, conv, runID, newEvent("run.warning", runID, map[string]any{"message": "工程记忆读取失败，本次未注入: " + err.Error()}), emit)
		return histMsgs
	}
	if len(mems) == 0 {
		return histMsgs
	}
	var b strings.Builder
	// REQ-641-0c2d T6：注入句称谓随模块更名「工程」（原「该工作区此前确认的记忆」）
	b.WriteString(fmt.Sprintf("以下是该工程此前确认的记忆（%d 条，跨会话有效——回答时作为长期背景参考）：\n", len(mems)))
	for _, m := range mems {
		b.WriteString("- " + m.Content + "\n")
	}
	s.emitAndRecord(ctx, conv, runID, newEvent("retrieval", runID, map[string]any{"source": "memory", "engineering_id": engID, "count": len(mems)}), emit)
	return append(histMsgs, schema.SystemMessage(strings.TrimSpace(b.String())))
}

// recallKB 知识库召回公共段（M13 抽取：inprocess 与外部推理后端两条路径共用）。
// 检索 → retrieval 事件 → 命中内容作为 System 消息追加到 histMsgs；任何失败降级不阻断。
func (s *Service) recallKB(ctx context.Context, conv *store.Conversation, agent *store.Agent, runID, input string, histMsgs []*schema.Message, emit EmitFn) []*schema.Message {
	if !(conv.EnableKB && conv.KBID != nil && *conv.KBID != "" && s.KB != nil) {
		return histMsgs
	}
	kbcfg, kerr := s.Store.GetKnowledgeBase(*conv.KBID)
	if kerr != nil {
		s.emitAndRecord(ctx, conv, runID, newEvent("run.warning", runID, map[string]any{"message": "知识库加载失败，本次回答未注入知识库内容: " + kerr.Error()}), emit)
		return histMsgs
	}
	// M14 D-KB4：graphrag 模式 KB 走 KG 扩展检索；KG 无命中降级向量检索（不阻断，事件标注 degraded）。
	// M16/REQ-128：detail 版返回命中路径上的实体/关系/claims 明细，随 retrieval 事件外显（过程可观测）。
	// REQ-355 R1：经 KBSource 接口（chat 侧投影类型）——注入文本与命中明细由实现方渲染返回。
	text, detail, mode, degraded, serr := s.KB.RetrieveContext(ctx, kbcfg, input, conv.TopK, conv.MinScore)
	hits := []KBHit{}
	if detail != nil {
		hits = detail.Hits
	}
	switch {
	case serr != nil:
		s.emitAndRecord(ctx, conv, runID, newEvent("run.warning", runID, map[string]any{"message": "知识库检索失败，本次回答未注入知识库内容: " + serr.Error()}), emit)
	case len(hits) > 0:
		hd := make([]map[string]any, 0, len(hits))
		for _, h := range hits {
			entry := map[string]any{"doc": h.Doc, "seq": h.Seq, "score": h.Score, "excerpt": h.Excerpt}
			if h.Spans != nil { // B1 引用溯源：命中区间（excerpt 内 rune 偏移，前端句级高亮）
				entry["spans"] = h.Spans
			}
			if h.Sources != nil { // REQ-241：wiki 页溯源定位（doc 标题+chunk 序号，回答可下钻原文）
				entry["sources"] = h.Sources
			}
			hd = append(hd, entry)
		}
		data := map[string]any{"kb_id": kbcfg.ID, "mode": mode, "hits": hd} // M14 ④：retrieval 事件带 mode
		if mode == "wiki" {                                                 // REQ-241：wiki 臂命中来源标注（沿 community 先例，过程可观测）
			data["source"] = "wiki"
		}
		if degraded {
			data["degraded"] = true
		}
		if mode == "graphrag" && detail != nil { // M16 ②：实体/关系明细（教学：KG 扩展路径可见）
			data["entities"] = detail.Entities
			data["relationships"] = detail.Relationships
			data["claims"] = detail.Claims
		}
		s.emitAndRecord(ctx, conv, runID, newEvent("retrieval", runID, data), emit)
		if text != "" {
			histMsgs = append(histMsgs, schema.SystemMessage(text))
		}
	case len(hits) == 0 && kbcfg.Mode == "graphrag" && s.Community != nil:
		// KB-5③（M35）：graphrag 库本地检索（KG 扩展 + 向量）全空 → 社区摘要兜底上下文
		//（SC-K7：对话内全局问答；摘要按需生成+缓存 D5；source=community 过程可观测）。
		if cctx, chits, ok := s.Community.CommunityContext(ctx, kbcfg.ID, kbcfg.KGConnID, input); ok {
			s.emitAndRecord(ctx, conv, runID, newEvent("retrieval", runID, map[string]any{
				"kb_id": kbcfg.ID, "mode": "community", "source": "community", "hits": chits,
			}), emit)
			histMsgs = append(histMsgs, schema.SystemMessage(cctx))
		}
	}
	return histMsgs
}

// persistRecallInjections REQ-516/M323（P03）：召回注入即落库（system 角色）——注入此前仅存活于
// 内存 histMsgs，steer 抢占轮 GenInput 经 buildRunContext 全量重建（ListMessages+ListToolEvents）
// 时本轮检索上下文不在任何持久化载体而静默丢失；落库后续轮历史可见（mergeToolTurns 对 system
// 原样保留；Eino 首条非 system 为 user 边界不受影响——注入恒在 user 之后）。失败仅告警不阻断
// （与召回降级同口径）。meta 记 recall_source 供审计溯源。
func (s *Service) persistRecallInjections(ctx context.Context, conv *store.Conversation, runID, src string, msgs []*schema.Message, emit EmitFn) {
	// REQ-631-2cea/M439⑤：召回注入去累积——同内容 system 注入已在近期历史（尾部 40 条）存在
	// 时不重复落库（治「同一记忆每轮累积一份」；steer 轮全量重建仍可见最近一份，REQ-516 语义保持）
	recent, lerr := s.Store.ListMessages(conv.ID)
	seen := map[string]bool{}
	if lerr == nil {
		if start := len(recent) - 40; start > 0 {
			recent = recent[start:]
		}
		for _, m := range recent {
			if m.Role == "system" {
				seen[m.Content] = true
			}
		}
	}
	for _, m := range msgs {
		if seen[m.Content] {
			continue
		}
		seen[m.Content] = true
		if _, ierr := s.Store.InsertMessage(&store.Message{
			ConversationID: conv.ID, Role: "system", Content: m.Content,
			Meta: `{"recall_source":"` + src + `"}`,
		}); ierr != nil {
			s.emitAndRecord(ctx, conv, runID, newEvent("run.warning", runID, map[string]any{
				"message": "召回注入落库失败（运行中插话续轮可能丢失该检索上下文）: " + ierr.Error(),
			}), emit)
			return
		}
	}
}

// recallCompanion 伴生图检索源并入（REQ-170 P2 / REQ-127~130 检索源矩阵）：agent.companion_ontology
// 开且检索源注入器在位时，按会话伴生图实体标签匹配本次输入，命中实体的定义与活跃关系边作为
// System 消息追加；retrieval 事件带 source=companion（过程可观测，与 KB retrieval 同形）。
// 失败降级不阻断（与 recallKB 同口径；低侵入三原则——对话主链路 0 改动语义，仅配置增量生效）。
func (s *Service) recallCompanion(ctx context.Context, conv *store.Conversation, agent *store.Agent, runID, input string, histMsgs []*schema.Message, emit EmitFn) []*schema.Message {
	// REQ-302/M106：会话级覆盖也放行（agent 未绑 + 会话显式绑定 = 仅该会话启用伴生召回）
	hasConvOverride := conv != nil && conv.CompanionOntologyID != nil && strings.TrimSpace(*conv.CompanionOntologyID) != ""
	if s.Companion == nil || agent == nil || (!agent.CompanionOntology && !hasConvOverride) {
		return histMsgs
	}
	text, entities, err := s.Companion.RetrievalContext(ctx, conv, agent, input)
	if err != nil {
		s.emitAndRecord(ctx, conv, runID, newEvent("run.warning", runID, map[string]any{"message": "伴生图检索失败，本次回答未注入伴生图内容: " + err.Error()}), emit)
		return histMsgs
	}
	if text == "" {
		// REQ-281：零命中也外显（原静默——绑定伴生的 agent「这次没召回」对用户不可见即不可解释）
		s.emitAndRecord(ctx, conv, runID, newEvent("retrieval", runID, map[string]any{
			"source": "companion", "conversation_id": conv.ID, "entities": []any{},
		}), emit)
		return histMsgs
	}
	s.emitAndRecord(ctx, conv, runID, newEvent("retrieval", runID, map[string]any{
		"source":          "companion",
		"conversation_id": conv.ID,
		"entities":        entities,
	}), emit)
	return append(histMsgs, schema.SystemMessage(text))
}

// injectSourceLabelCN 注入源中文标签（REQ-576 截断警告人话——与前端 eventRegistry.injectSourceLabel 同口径）。
func injectSourceLabelCN(src string) string {
	switch src {
	case "kb":
		return "知识库召回"
	case "companion":
		return "伴生本体召回"
	case "ontology_guide":
		return "本体方案指引"
	case "project_dir":
		return "项目本地目录"
	case "memory":
		return "工程记忆"
	default:
		return src
	}
}
