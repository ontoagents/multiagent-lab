// Loop 域旁支·产品编排横切：对话对比窗格（REQ-19e/19f）——组级历史快照共享/窗格 Agent 派生/pane meta；非五层单域。REQ-676-ff89/M486-ff89 分域归位：自 runner.go 语句逐字搬移，零行为变更。
package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// PaneConfig 对比窗格单项覆盖（REQ-19f/143/144）：智能体 / 模型连接 / 知识库 / 本体运行方案 /
// 推理参数（温度）/ 系统提示词临时改写 / 技能开关；空 = 继承对话当前配置。
// NoHistory = 窗格级「不携带历史」开关（干净对照，默认共享完整对话历史）。
type PaneConfig struct {
	AgentID          string   `json:"agent_id,omitempty"`
	ModelConnID      string   `json:"model_conn_id,omitempty"`
	KBID             string   `json:"kb_id,omitempty"`
	RuntimeProfileID string   `json:"runtime_profile_id,omitempty"`
	Temperature      *float64 `json:"temperature,omitempty"`   // REQ-144：推理参数覆盖（作用于窗格 Agent 副本）
	Instruction      string   `json:"instruction,omitempty"`   // REQ-144：系统提示词临时改写（仅本窗格）
	EnableSkills     *bool    `json:"enable_skills,omitempty"` // REQ-144：技能开关（REQ-19g 口径，窗格级）
	NoHistory        bool     `json:"no_history,omitempty"`
}

// RunCompare 对比模式运行（REQ-19e/19f）：一次提问 → N 路（2~4 窗格）并行，事件经同一 SSE 流
// 以窗格 run_id 区分（契约与单路一致）。语义：
//  1. 用户消息组级仅落一条（共享提问）；
//  2. 历史快照组级取一次再按路复制——先完成窗格的答案不进入其他窗格上下文（对照实验隔离）；
//  3. 每窗格独立 runID 独立装配（单项覆盖见 PaneConfig，未设置项继承对话/智能体当前配置）；
//  4. 停止为整组（cancels[convID] 组级一处注册，stop 终止全部 N 路，已生成内容保留落库）；
//  5. 助手消息按窗格落库，meta 记录 pane/覆盖配置（回放可溯源）。
//
// 边界：docker 沙箱与外部 CLI 推理后端暂不支持对比（单项覆盖在这两类后端不可保证），整组报错不运行；
// 窗格内 ask_human/审批中断仍走会话级单槽 interrupt_state（多窗格同时中断时以最后写入为准，学习尺度可接受）。
func (s *Service) RunCompare(ctx context.Context, conv *store.Conversation, agent *store.Agent, groupRunID string, paneRunIDs []string, in RunInput, emit EmitFn) (*RunResult, error) {
	if emit == nil {
		emit = func(*Event) {}
	}
	groupErr := func(code, msg string) (*RunResult, error) {
		emit(newEvent("run.error", groupRunID, map[string]any{"code": code, "message": msg}))
		return nil, errors.New(msg)
	}
	if np := len(in.Panes); np < 2 || np > 4 || np != len(paneRunIDs) {
		return groupErr("compare_invalid_panes", fmt.Sprintf("对比窗格数须为 2~4 且与 run_id 数对齐（got %d/%d）", len(in.Panes), len(paneRunIDs)))
	}
	if agent == nil {
		return groupErr("agent_missing", "conversation has no agent to run")
	}
	// REQ-143：后端能力守卫从组级下沉为窗格级——各窗格按所选 Agent 独立判定（继承默认 Agent 的窗格
	// 若为 docker/外部 CLI 后端同样报错该窗格），其余窗格不受阻

	// 挂起中断组级统一放弃一次（窗格内 conv 副本已清空 InterruptState，不再重复告警/清库）
	if conv.InterruptState != "" {
		s.abandonInterrupt(ctx, conv, groupRunID, emit)
		conv.InterruptState = ""
	}

	// 1) 共享用户消息（仅一条）
	userMsg := &store.Message{ConversationID: conv.ID, Role: "user", Content: in.Input}
	if _, err := s.Store.InsertMessage(userMsg); err != nil {
		return nil, fmt.Errorf("save user message: %w", err)
	}

	// 2) 组级历史快照（含刚落库的提问）；NoHistory 窗格用「仅本轮提问」快照（REQ-143③ 干净对照）
	history, err := s.Store.ListMessages(conv.ID)
	if err != nil {
		return nil, err
	}
	histMsgs := BuildHistoryMessages(history)
	noHistMsgs := BuildHistoryMessages([]*store.Message{userMsg})

	// 3) 组级取消注册（stop 整组终止）
	runCtx, cancel := context.WithCancel(ctx)
	s.mu.Lock()
	s.cancels[conv.ID] = cancel
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.cancels, conv.ID)
		s.mu.Unlock()
		cancel()
	}()

	// 4) 每窗格独立管线（REQ-143：按窗格解析 Agent 并独立装配；失败各路独立报错不互相阻断）
	var wg sync.WaitGroup
	for i := range in.Panes {
		pc, runID := in.Panes[i], paneRunIDs[i]
		wg.Add(1)
		go func() {
			defer wg.Done()
			pa, err := s.resolvePaneAgent(agent, pc)
			if err != nil {
				emit(newEvent("run.error", runID, map[string]any{"code": "compare_backend_unsupported", "message": fmt.Sprintf("窗格 %d：%v", i+1, err)}))
				return
			}
			hm := histMsgs
			if pc.NoHistory {
				hm = noHistMsgs
			}
			// REQ-201 A2：对比窗格按本窗格 Agent 的预算档纯裁剪（不触发压缩摘要，保持窗格对照纯净）
			if b := ContextBudget(pa.ContextMode); b > 0 {
				kept, desc := trimMessagesToBudget(hm, b)
				if desc != "" {
					emit(newEvent("run.warning", runID, map[string]any{"message": fmt.Sprintf("窗格 %d：%s", i+1, desc)}))
				}
				hm = kept
			}
			_, _ = s.runOnce(runCtx, paneConversation(conv, pc), paneAgent(pa, pc), runID,
				in.Input, in.DebugLevel, in.DebugPersist, emit,
				runOpts{HistMsgs: hm, SkipUserMessage: true, AssistantMeta: paneMetaJSON(i, runID, pa, pc)})
		}()
	}
	wg.Wait()
	return &RunResult{}, nil
}

// resolvePaneAgent 解析窗格 Agent（REQ-143②）：窗格指定 agent_id → 加载该 Agent（完整配置独立装配）；
// 空 → 继承对话当前 Agent。docker 沙箱 / 外部 CLI 推理后端的窗格明确报错（对比窗格的单项覆盖语义
// 在这两类后端不可保证），错误为窗格级不阻断整组。
func (s *Service) resolvePaneAgent(def *store.Agent, pc PaneConfig) (*store.Agent, error) {
	ag := def
	if pc.AgentID != "" {
		if pc.AgentID != def.ID {
			loaded, err := s.Store.GetAgent(pc.AgentID)
			if err != nil {
				return nil, fmt.Errorf("所选智能体不存在或已删除（%s）", pc.AgentID)
			}
			ag = loaded
		}
	}
	if ag.RuntimeBackend != "" && ag.RuntimeBackend != "inprocess" {
		return nil, fmt.Errorf("智能体 %q 为 %s 沙箱执行后端，不支持对比窗格", ag.Name, ag.RuntimeBackend)
	}
	if s.Inference != nil && s.Inference.IsExternal(ag.InferenceBackend) {
		return nil, fmt.Errorf("智能体 %q 为外部 CLI 推理后端（%s），不支持对比窗格", ag.Name, ag.InferenceBackend)
	}
	return ag, nil
}

// paneConversation 应用窗格知识库/本体运行方案/技能开关覆盖（REQ-143/144；
// 空 = 继承对话配置，含继承「未开启」状态）。
func paneConversation(conv *store.Conversation, pc PaneConfig) *store.Conversation {
	if pc.KBID == "" && pc.RuntimeProfileID == "" && pc.EnableSkills == nil {
		return conv
	}
	cp := *conv
	cp.InterruptState = "" // 组级已处理，窗格内不再触发
	if pc.EnableSkills != nil {
		v := *pc.EnableSkills
		cp.EnableSkills = &v
	}
	if pc.KBID != "" {
		id := pc.KBID
		cp.KBID = &id
		cp.EnableKB = true
	}
	if pc.RuntimeProfileID != "" {
		id := pc.RuntimeProfileID
		cp.RuntimeProfileID = &id
		cp.OntologyEnabled = true
	}
	return &cp
}

// paneAgent 应用窗格智能体覆盖（REQ-143/144）：模型连接 / 推理参数（温度）/ 系统提示词临时改写；
// 任一字段覆盖即克隆 Agent 副本，不污染原对象。无效连接由装配层报错，与单路一致。
func paneAgent(ag *store.Agent, pc PaneConfig) *store.Agent {
	if ag == nil || (pc.ModelConnID == "" && pc.Temperature == nil && pc.Instruction == "") {
		return ag
	}
	cp := *ag
	if pc.ModelConnID != "" {
		id := pc.ModelConnID
		cp.ModelConnID = &id
	}
	if pc.Temperature != nil {
		t := *pc.Temperature
		cp.Temperature = &t
	}
	if pc.Instruction != "" {
		cp.Instruction = pc.Instruction
	}
	return &cp
}

func paneMetaJSON(idx int, runID string, ag *store.Agent, pc PaneConfig) string {
	ov := map[string]any{
		"model_conn_id": pc.ModelConnID, "kb_id": pc.KBID, "runtime_profile_id": pc.RuntimeProfileID,
	}
	if pc.Temperature != nil {
		ov["temperature"] = *pc.Temperature
	}
	if pc.Instruction != "" {
		ov["instruction"] = pc.Instruction
	}
	if pc.EnableSkills != nil {
		ov["enable_skills"] = *pc.EnableSkills
	}
	b, err := json.Marshal(map[string]any{
		"compare": true, "pane": idx, "run_id": runID,
		"agent_id": agentIDOf(ag), "no_history": pc.NoHistory,
		"overrides": ov,
	})
	if err != nil {
		return ""
	}
	return string(b)
}
