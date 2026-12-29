// Harness 域：执行世界分发透传——docker/k8s 沙箱 agentd /run SSE 透传（REQ-191/225/660）、A2A 代理直通（REQ-625）。历史权威在主平台，事件流重写会话归属。REQ-676-ff89/M486-ff89 分域归位：自 runner.go 语句逐字搬移，零行为变更。
package chat

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/ontoagents/ontoagents/backend/internal/a2a"

	"github.com/ontoagents/ontoagents/backend/internal/runtime"
	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// emitAndRecord 发送事件并落 run_event 表（时间线可回放，验收5）。
// runA2AProxy 代理 agent 运行（REQ-625/M471，REQ-637 售后同轮对称面）：复用 a2a 成员委派链
// （a2aMemberInvoke——SendImmediate/流式＋poll＋input-required 透传＋REQ-319 降级语义＋A2A
// 协议事件），本地零 LLM 调用。连接器解析＝agent.Connectors 里恰一个 kind=a2a（0 个/多个=run
// error 人话）；自引用端点拒绝（REQ-624 对称）；外部全文=助手消息（直聊会话树语义）。
func (s *Service) runA2AProxy(ctx context.Context, conv *store.Conversation, agent *store.Agent, runID string, input string, emit EmitFn) (*RunResult, error) {
	res := &RunResult{}
	var a2aConn *store.Connector
	n := 0
	for _, id := range agent.Connectors {
		c, err := s.Store.GetConnector(id)
		if err != nil || c == nil || c.Kind != store.ConnectorKindA2A {
			continue
		}
		n++
		a2aConn = c
	}
	if n != 1 {
		msg := "代理 agent（A2A 执行后端）要求恰授权一个 a2a 连接器"
		if n == 0 {
			msg += "——当前未授权任何 a2a 连接器，请在智能体侧板「对外集成」授权"
		} else {
			msg += fmt.Sprintf("——当前授权了 %d 个，请保留恰一个", n)
		}
		s.emitAndRecord(ctx, conv, runID, newEvent("run.error", runID, map[string]any{"message": msg}), emit)
		res.Error = msg
		return res, nil
	}
	endpoint, _ := a2aConn.Config["url"].(string)
	if IsSelfA2AEndpoint(endpoint) {
		msg := "A2A 端点指向本平台 A2A 面（自引用）——代理 agent 拒绝运行（REQ-624 自环防护）"
		s.emitAndRecord(ctx, conv, runID, newEvent("run.error", runID, map[string]any{"message": msg}), emit)
		res.Error = msg
		return res, nil
	}
	negotiated, _ := a2a.Negotiate(a2aConn.CardJSON, endpoint)
	pollSec := 2.0
	if v, ok := a2aConn.Config["poll_interval_seconds"].(float64); ok && v > 0 {
		pollSec = v
	}
	streaming := false
	if p := ExternalMemberProfile(a2aConn, nil); p != nil {
		if v, ok := p["streaming"].(bool); ok {
			streaming = v
		}
	}
	var headers map[string]string
	if s.Assembler != nil {
		headers = s.Assembler.mcpHeaders(a2aConn)
	}
	deps := a2aMemberDeps{
		Name: a2aConn.Name, Endpoint: negotiated.Endpoint, Version: negotiated.Version, Tenant: negotiated.Tenant,
		Headers: headers, PollSec: pollSec, Streaming: streaming,
	}
	out, err := a2aMemberInvoke(ctx, deps, input)
	if err != nil {
		msg := "外部 Agent 执行失败：" + truncateRunes(err.Error(), 300)
		s.emitAndRecord(ctx, conv, runID, newEvent("run.error", runID, map[string]any{"message": msg}), emit)
		res.Error = msg
		return res, nil
	}
	userMsg := &store.Message{ConversationID: conv.ID, Role: "user", Content: input}
	if _, uerr := s.Store.InsertMessage(userMsg); uerr != nil {
		return nil, fmt.Errorf("save user message: %w", uerr)
	}
	aid := store.NewID()
	am := &store.Message{ID: aid, ConversationID: conv.ID, Role: "assistant", Content: out}
	if _, aerr := s.Store.InsertMessage(am); aerr != nil {
		return nil, fmt.Errorf("save assistant message: %w", aerr)
	}
	emit(newEvent("message.segment", runID, map[string]any{"text": out, "message_id": aid}))
	s.emitAndRecord(ctx, conv, runID, newEvent("run.finished", runID, map[string]any{
		"finish": "stop", "backend": "a2a",
	}), emit)
	res.AssistantMessageID = aid
	return res, nil
}

// agentdRunRequest 沙箱 /run 请求体（与 cmd/agentd 对齐）。
type agentdRunRequest struct {
	Input            string          `json:"input"`
	RunID            string          `json:"run_id"`
	DebugLevel       int             `json:"debug_level,omitempty"` // M17 阶段二：调试档经沙箱请求透传
	DebugPersist     bool            `json:"debug_persist,omitempty"`
	History          []store.Message `json:"history,omitempty"` // 不含最后一条 user（沙箱 Run 会存 input）
	RuntimeProfileID *string         `json:"runtime_profile_id,omitempty"`
	OntologyEnabled  bool            `json:"ontology_enabled,omitempty"`
	// REQ-660/REQ-637 售后（场景方案 §5.8）：任务上下文透传——简报（含上游交付段）追加进容器内
	// 系统提示词，生效目录作为容器内文件工具与命令执行的根（容器启动按同路径挂载）。空=非任务会话。
	TaskBrief   string `json:"task_brief,omitempty"`
	TaskWorkDir string `json:"task_work_dir,omitempty"`
}

// runDocker docker 沙箱后端执行（§6.3，M10）：用户消息主平台落库 → 配置经启动时下发、
// history 随请求下发 → agentd 容器内同一装配代码运行 → SSE 事件透传并记录 →
// assistant 文本聚合落主平台库。对话历史权威数据在主平台（容器可随时重建）。
// debug/debugPersist 随 /run 载荷透传（M17 阶段二沙箱通道，10a 实测补齐实际断链）。
func (s *Service) runDocker(ctx context.Context, conv *store.Conversation, agent *store.Agent, runID string, input string, debug int, debugPersist bool, emit EmitFn) (*RunResult, error) {
	res := &RunResult{}
	start := time.Now()
	if emit == nil {
		emit = func(*Event) {}
	}

	// 1) 用户消息主平台落库（历史权威在主平台）
	userMsg := &store.Message{ConversationID: conv.ID, Role: "user", Content: input}
	if _, err := s.Store.InsertMessage(userMsg); err != nil {
		return nil, fmt.Errorf("save user message: %w", err)
	}
	history, err := s.Store.ListMessages(conv.ID)
	if err != nil {
		return nil, err
	}
	// 去掉最后一条 user（agentd 端 Run 内部会存 input，避免重复）
	if len(history) > 0 && history[len(history)-1].Role == "user" {
		history = history[:len(history)-1]
	}
	histVals := make([]store.Message, len(history))
	for i, m := range history {
		histVals[i] = *m
	}

	// 2) 确保沙箱实例就绪（10c：作用域 run 时每次 Run 独立容器，收尾即清；REQ-191：
	// 作用域可由运行环境 DB 配置覆盖 env——后端实现 Scoper 时用其配置值）
	runScoped := runtime.ScopeEffective(s.Runtime) == "run"
	spec := runtime.StartSpec{AgentID: agent.ID, Memory: agent.SandboxMemory, CPUs: agent.SandboxCPUs, WorkDir: agent.WorkDir}
	if runScoped {
		spec.RunID = runID
	}
	// REQ-660/REQ-637 售后（场景方案 §5.8）：会话绑定任务时生效目录随容器按同路径挂载——任务目录
	// 是文件工具的授权根（与进程内 resolveWorkRoot 首位一致）；非任务会话仍挂智能体自身目录。
	brief, taskDir := s.dockerTaskContext(conv)
	if taskDir != "" {
		spec.WorkDir = taskDir
	}
	ep, err := s.Runtime.Start(ctx, spec)
	if err != nil {
		s.emitAndRecord(ctx, conv, runID, newEvent("run.error", runID, map[string]any{
			"code": "sandbox_start_failed", "message": err.Error(), "elapsed_ms": time.Since(start).Milliseconds(),
		}), emit)
		res.Error = err.Error()
		return res, nil
	}
	if runScoped {
		// per-run 容器用后即清：Run 结束（成功/失败/客户端断开）都回收；清理上下文独立于
		// Run ctx（断开时 Run ctx 已取消，清理仍需执行）
		defer func() {
			cleanupCtx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			if serr := s.Runtime.Stop(cleanupCtx, runtime.StopSpec{AgentID: agent.ID, RunID: runID}); serr != nil {
				log.Printf("[runtime] per-run sandbox cleanup %s: %v", runID, serr)
			}
		}()
	}

	// 3) POST {endpoint}/run 并透传 SSE
	body, _ := json.Marshal(agentdRunRequest{
		Input: input, RunID: runID, History: histVals,
		RuntimeProfileID: conv.RuntimeProfileID, OntologyEnabled: conv.OntologyEnabled,
		DebugLevel: debug, DebugPersist: debugPersist,
		TaskBrief: brief, TaskWorkDir: taskDir,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ep.URL+"/run", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 10 * time.Minute}).Do(req)
	if err != nil {
		s.emitAndRecord(ctx, conv, runID, newEvent("run.error", runID, map[string]any{
			"code": "sandbox_unreachable", "message": err.Error(), "elapsed_ms": time.Since(start).Milliseconds(),
		}), emit)
		res.Error = err.Error()
		return res, nil
	}
	defer resp.Body.Close()

	var buf strings.Builder
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 1024*1024), 1024*1024)
	curEvent := ""
	rewrite := func(raw json.RawMessage) json.RawMessage {
		var m map[string]any
		if json.Unmarshal(raw, &m) != nil {
			return raw
		}
		m["conversation_id"] = conv.ID // 事件流会话 ID 重写为主平台会话
		if curEvent == "run.started" {
			m["backend"] = s.Runtime.Name() // docker|k8s（2026-09-29 修正：原硬编码 docker 致 k8s 事件标注失真）
		}
		b, err := json.Marshal(m)
		if err != nil {
			return raw
		}
		return b
	}
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			curEvent = strings.TrimSpace(strings.TrimPrefix(line, "event: "))
		case strings.HasPrefix(line, "data: "):
			raw := json.RawMessage(strings.TrimSpace(strings.TrimPrefix(line, "data: ")))
			ev := &Event{Type: curEvent, RunID: runID, Ts: time.Now().UTC().Format(time.RFC3339Nano), Data: rewrite(raw)}
			// assistant 文本聚合（message.delta 与主平台 inprocess 语义一致）。
			// agentd 事件为平台信封 {type,run_id,ts,data:{...}}，delta 在 data 内层（10a 实测：
			// 此前只读顶层 delta，docker 运行的助手消息从未落库）
			if curEvent == "message.delta" {
				var d struct {
					Delta string `json:"delta"`
					Data  struct {
						Delta string `json:"delta"`
					} `json:"data"`
				}
				if json.Unmarshal(raw, &d) == nil {
					if d.Data.Delta != "" {
						buf.WriteString(d.Data.Delta)
					} else {
						buf.WriteString(d.Delta)
					}
				}
			}
			if curEvent == "run.error" {
				var d struct {
					Data struct {
						Message string `json:"message"`
					} `json:"data"`
					Message string `json:"message"`
				}
				if json.Unmarshal(raw, &d) == nil {
					if d.Data.Message != "" {
						res.Error = d.Data.Message
					} else {
						res.Error = d.Message
					}
				}
			}
			s.emitAndRecord(ctx, conv, runID, ev, emit)
			curEvent = ""
		}
	}

	// 4) assistant 消息聚合落库（无错误且有输出时）
	if res.Error == "" && buf.Len() > 0 {
		asg := &store.Message{ConversationID: conv.ID, Role: "assistant", Content: buf.String()}
		if m, err := s.Store.InsertMessage(asg); err == nil {
			res.AssistantMessageID = m.ID
		}
	}
	return res, nil
}
