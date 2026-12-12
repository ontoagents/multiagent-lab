// Package a2a REQ-369/M167：A2A（Agent2Agent）协议端点暴露——平台智能体经 A2A 标准化对外，
// 外部 Agent 客户端可发现（Agent Card）/委派（发送消息）/对话（contextId 多轮）。
// 协议面（JSON-RPC 绑定）：发送（异步任务化：立即回 working 态 task，后台跑完转 completed）/
// 流式订阅（SSE）/任务查询（轮询）/任务取消（chat.Stop 承接）；ListTasks、SubscribeToTask、
// push notifications 与扩展卡片不做（卡片 capabilities 如实标注）。
//
// REQ-659-ae9c/M467-ae9c 版本协商与 v1.0 对齐：同一套任务核心出两套线格式，按请求的 A2A-Version 头
// （Major.Minor，空值＝0.3）选择——0.3＝kebab-case 状态、Part 带 kind 判别字段、message/send 等旧方法名、
// 发送即回 working 态；1.0＝TASK_STATE_*/ROLE_* 枚举名、Part 无 kind、PascalCase 方法名、SendMessage 的
// 结果是 {task} 包装、缺省阻塞到终态或挂起态（returnImmediately 才立即返回）、流式帧为 statusUpdate/
// artifactUpdate、错误带 google.rpc.ErrorInfo 明细。卡片以有序的 supportedInterfaces 广告两个版本，
// 旧字段（url/preferredTransport/protocolVersion=0.3）保留给只认旧卡片形态的客户端。
// 任务映射进程内（沿 ai-draft 口径：重启丢任务映射，任务查询回读落库行）；contextId=平台会话 id——
// 同一 contextId 连续发送即多轮对话（平台历史承载）。
// 鉴权沿平台全局 accessAuth（PLATFORM_TOKEN 未设置=零开销透传，16 号 §11 口径）。
package a2a

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// 协议版本（A2A-Version 头，Major.Minor——补丁号不参与协商）。
const (
	Version03 = "0.3"
	Version10 = "1.0"
)

// SupportedVersions 本端点支持的协议版本（顺序＝偏好顺序，首个优先）。
var SupportedVersions = []string{Version10, Version03}

// sendBlockWait 1.0 阻塞发送的等待上限（后台执行自身 10 分钟超时，留余量）。
const sendBlockWait = 10*time.Minute + 15*time.Second

// Task A2A 任务（进程内生命周期：submitted→working→completed|failed|canceled）。
type Task struct {
	ID           string           `json:"id"`
	ContextID    string           `json:"contextId"` // =平台会话 id（多轮延续锚）
	AgentID      string           `json:"-"`
	State        string           `json:"state"`
	Timestamp    string           `json:"timestamp,omitempty"`
	ArtifactText string           `json:"-"`
	ErrorText    string           `json:"-"`
	History      []map[string]any `json:"-"`
	// done 后台执行结束信号（发送的后台运行收尾时关闭——1.0 阻塞模式等它；查询/取消路径没有）。
	done chan struct{}
}

// 状态与角色的 1.0 枚举名（规范 proto：TaskState／Role）。
var (
	stateV10 = map[string]string{
		"submitted": "TASK_STATE_SUBMITTED", "working": "TASK_STATE_WORKING", "completed": "TASK_STATE_COMPLETED",
		"failed": "TASK_STATE_FAILED", "canceled": "TASK_STATE_CANCELED", "rejected": "TASK_STATE_REJECTED",
		"input-required": "TASK_STATE_INPUT_REQUIRED", "auth-required": "TASK_STATE_AUTH_REQUIRED",
	}
	roleV10 = map[string]string{"user": "ROLE_USER", "agent": "ROLE_AGENT"}
)

// a2aTime 时间戳的 ISO 8601 UTC 毫秒形态（规范 §5.6.1）。
func a2aTime(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z07:00") }

// normTimestamp 存量的秒级时间戳补成毫秒形态（解析不了的原文返回）。
func normTimestamp(ts string) string {
	if t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(ts)); err == nil {
		return a2aTime(t)
	}
	return ts
}

// NormalizeVersion 版本串规范化：取 Major.Minor（"1.0.1"→"1.0"）；不是「主.次」两段数字返回空串。
func NormalizeVersion(v string) string {
	parts := strings.Split(strings.TrimSpace(v), ".")
	if len(parts) < 2 {
		return ""
	}
	major, minor := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
	for _, p := range []string{major, minor} {
		if p == "" || strings.Trim(p, "0123456789") != "" {
			return ""
		}
	}
	return major + "." + minor
}

// taskJSON 任务快照的 wire 形态（按协商的协议版本出）。
func (t *Task) taskJSON(ver string) map[string]any {
	if ver == Version10 {
		return t.taskJSONV10()
	}
	status := map[string]any{"state": t.State, "timestamp": t.Timestamp}
	if t.ErrorText != "" {
		status["message"] = map[string]any{
			"role":  "agent",
			"parts": []map[string]any{{"kind": "text", "text": t.ErrorText}},
		}
	}
	out := map[string]any{
		"id":        t.ID,
		"contextId": t.ContextID,
		"status":    status,
		"kind":      "task",
	}
	if t.History != nil {
		out["history"] = t.History
	}
	if t.ArtifactText != "" {
		out["artifacts"] = []map[string]any{{
			"taskId": t.ID,
			"parts":  []map[string]any{{"kind": "text", "text": t.ArtifactText}},
		}}
	}
	return out
}

// textPartsV10 1.0 文本 Part（无 kind 判别字段——按成员判别，mediaType 随给）。
func textPartsV10(text string) []map[string]any {
	return []map[string]any{{"text": text, "mediaType": "text/plain"}}
}

// statusV10 1.0 的 status 对象（问题文本／失败原因经 status.message 外发，与 0.3 的 status.message 对偶）。
func (t *Task) statusV10() map[string]any {
	state, ok := stateV10[t.State]
	if !ok {
		state = "TASK_STATE_UNSPECIFIED"
	}
	st := map[string]any{"state": state, "timestamp": normTimestamp(t.Timestamp)}
	if t.ErrorText != "" {
		st["message"] = map[string]any{"role": "ROLE_AGENT", "messageId": "status-" + t.ID, "parts": textPartsV10(t.ErrorText)}
	}
	return st
}

// historyV10 1.0 的 history（内部与落库沿 0.3 形态；没有 messageId 的存量条目按任务与角色补定值）。
func (t *Task) historyV10() []map[string]any {
	out := make([]map[string]any, 0, len(t.History))
	for _, h := range t.History {
		role, _ := h["role"].(string)
		text := firstText(h["parts"])
		id, _ := h["messageId"].(string)
		if id == "" {
			id = "m-" + t.ID + "-" + role
		}
		out = append(out, map[string]any{
			"messageId": id, "contextId": t.ContextID, "taskId": t.ID,
			"role": roleV10[role], "parts": textPartsV10(text),
		})
	}
	return out
}

// firstText 一组 Part 里文本部分的拼接（带不带 kind 判别字段都认）。
func firstText(parts any) string {
	list, _ := parts.([]map[string]any)
	var b strings.Builder
	for _, p := range list {
		if k, _ := p["kind"].(string); k != "" && k != "text" {
			continue
		}
		if s, ok := p["text"].(string); ok {
			b.WriteString(s)
		}
	}
	return b.String()
}

// taskJSONV10 1.0 线形态的任务：无 kind、枚举名、产物带必填的 artifactId。
func (t *Task) taskJSONV10() map[string]any {
	out := map[string]any{"id": t.ID, "contextId": t.ContextID, "status": t.statusV10()}
	if t.History != nil {
		out["history"] = t.historyV10()
	}
	if t.ArtifactText != "" {
		out["artifacts"] = []map[string]any{{"artifactId": "artifact-" + t.ID, "parts": textPartsV10(t.ArtifactText)}}
	}
	return out
}

// streamFrameV10 1.0 流式帧（规范 §6.2：首帧 task，其后 statusUpdate／artifactUpdate；无 final 字段，
// 终态由流关闭表达）。
func streamFrameV10(kind string, t *Task) map[string]any {
	switch kind {
	case "status":
		return map[string]any{"statusUpdate": map[string]any{"taskId": t.ID, "contextId": t.ContextID, "status": t.statusV10()}}
	case "artifact":
		return map[string]any{"artifactUpdate": map[string]any{
			"taskId": t.ID, "contextId": t.ContextID,
			"artifact":  map[string]any{"artifactId": "artifact-" + t.ID, "parts": textPartsV10(t.ArtifactText)},
			"append":    false, // 过程快照是累积全文，整份替换
			"lastChunk": t.State != "working",
		}}
	default:
		return map[string]any{"task": t.taskJSONV10()}
	}
}

// applyHistoryLength 按 historyLength 裁剪任务回执里的 history（nil＝不限；0＝不带；n＝最近 n 条）。
func applyHistoryLength(task map[string]any, n *int) map[string]any {
	if n == nil {
		return task
	}
	if *n <= 0 {
		delete(task, "history")
		return task
	}
	if h, ok := task["history"].([]map[string]any); ok && len(h) > *n {
		task["history"] = h[len(h)-*n:]
	}
	return task
}

// RunFunc 一次对话运行的可注入执行器（生产装配=chat.Run+伴生收尾+最终助手消息读取；
// 测试注入假执行器）。
type RunFunc func(ctx context.Context, conv *store.Conversation, agent *store.Agent, runID, input string) (string, error)

// Service A2A 端点服务。
type Service struct {
	Store   *store.Store
	BaseURL string // 卡片 url 对外基址（A2A_AGENT_BASE_URL，缺省 http://127.0.0.1:8080）
	RunFunc RunFunc

	// Stop 会话打断钩子（api 装配注入 chat.Stop——a2a 包不反向依赖 chat；nil=取消仅改状态）
	Stop func(conversationID string) bool
	// Busy 会话运行判据（api 装配注入 chat.IsRunning；nil=不设闸）——REQ-441/M237：
	// 同 contextId 并发 message/send 双跑防互踩（会话级单运行）。
	Busy func(conversationID string) bool
	// RunStreamFunc REQ-442/M238：流式执行器（message/stream 用）——onProgress 回调携带
	// 累积部分文本（服务端节流为对外快照）；nil=回落 RunFunc（仅首末快照）。
	RunStreamFunc func(ctx context.Context, conv *store.Conversation, agent *store.Agent, runID, input string, onProgress func(partial string)) (string, error)
	// ResumeFunc REQ-443/M239：答案续跑执行器——同 contextId 再 send 且会话挂起 ask_human 时
	// input 作答走本执行器（api 装配注入 chat.Resume 管线）；nil=按新 Run 处理。
	ResumeFunc RunFunc
	mu         sync.Mutex
	tasks      map[string]*Task
}

// New 构造（始终可用；BaseURL 读 A2A_AGENT_BASE_URL）。
func New(st *store.Store) *Service {
	base := strings.TrimRight(os.Getenv("A2A_AGENT_BASE_URL"), "/")
	if base == "" {
		base = "http://127.0.0.1:8080"
	}
	return &Service{Store: st, BaseURL: base, tasks: map[string]*Task{}}
}

// AgentCard A2A Agent Card（每智能体一卡）。1.0 形态：supportedInterfaces 有序广告两个协议版本
// （同一 JSON-RPC 端点按 A2A-Version 头协商，首个优先）；0.3 的旧字段保留——取值如实（0.3），
// 只认旧卡片形态的客户端据此仍能握手。
func (s *Service) AgentCard(agent *store.Agent) map[string]any {
	desc := strings.TrimSpace(agent.Description)
	skillDesc := desc
	if skillDesc == "" {
		inst := strings.TrimSpace(agent.Instruction)
		if len(inst) > 160 {
			inst = inst[:160] + "…"
		}
		skillDesc = inst
	}
	endpoint := fmt.Sprintf("%s/api/a2a/agents/%s", s.BaseURL, agent.ID)
	interfaces := make([]map[string]any, 0, len(SupportedVersions))
	for _, v := range SupportedVersions {
		interfaces = append(interfaces, map[string]any{"url": endpoint, "protocolBinding": "JSONRPC", "protocolVersion": v})
	}
	card := map[string]any{
		"name":                agent.Name,
		"description":         desc,
		"version":             "0.1.0",
		"supportedInterfaces": interfaces,
		"capabilities": map[string]any{
			"streaming":         true, // REQ-442/M238：server 侧 message/stream SSE 已启用（与 client SendStream 对偶）
			"pushNotifications": false,
		},
		"defaultInputModes":  []string{"text/plain"},
		"defaultOutputModes": []string{"text/plain"},
		"skills": []map[string]any{{
			"id":          agent.ID,
			"name":        agent.Name,
			"description": skillDesc,
			"tags":        []string{"ontoagents", "agent"},
		}},
		// REQ-444/M240：provider 元数据 + 鉴权声明（PLATFORM_TOKEN 启用时 bearer——凭据要求对外可发现）
		"provider": map[string]any{"organization": "ontoagents", "url": s.BaseURL},
		// 0.3 旧字段（1.0 已由 supportedInterfaces 取代）——兼容既有客户端
		"url":                endpoint,
		"preferredTransport": "JSONRPC",
		"protocolVersion":    Version03,
	}
	if os.Getenv("PLATFORM_TOKEN") != "" {
		card["securitySchemes"] = map[string]any{
			"bearer": map[string]any{"type": "http", "scheme": "bearer"},
		}
		requirements := []map[string]any{{"bearer": []string{}}}
		card["security"] = requirements
		card["securityRequirements"] = requirements // 1.0 proto 字段名（规范样例仍写 security——两个都给）
	}
	return card
}

// ---- JSON-RPC ----

type rpcRequest struct {
	ID     any             `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

func rpcResult(id any, result any) map[string]any {
	return map[string]any{"jsonrpc": "2.0", "id": id, "result": result}
}
func rpcError(id any, code int, msg string) map[string]any {
	return map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": msg}}
}

// 错误码。-32001／-32002 与 1.0 规范 §5.4 一致；-32003／-32004 是 REQ-441/443 在 0.3 线格式上定的
// 自定义码（会话忙／审批档闸门）——1.0 线格式下这两个闸门改按规范报 UnsupportedOperation（-32004）
// 并带 cause，-32003 不再出现（规范里它是 PushNotificationNotSupported）。
const (
	errTaskNotFound        = -32001
	errMethodNotSupported  = -32601
	errInvalidParams       = -32602
	errTaskNotCancelable   = -32002
	errConversationBusy    = -32003 // 0.3 线格式：会话级单运行闸（REQ-441/M237）
	errApprovalRequired    = -32004 // 0.3 线格式：审批档闸门（REQ-443/M239）
	errUnsupportedOp       = -32004 // 1.0：UnsupportedOperationError
	errVersionNotSupported = -32009 // 1.0：VersionNotSupportedError
)

// reasonV10 错误码对应的 1.0 错误明细 reason（规范 §5.4 错误类型的 UPPER_SNAKE_CASE）；标准 JSON-RPC
// 错误码没有对应项（明细可选）。
func reasonV10(code int) string {
	switch code {
	case errTaskNotFound:
		return "TASK_NOT_FOUND"
	case errTaskNotCancelable:
		return "TASK_NOT_CANCELABLE"
	case errUnsupportedOp:
		return "UNSUPPORTED_OPERATION"
	case errVersionNotSupported:
		return "VERSION_NOT_SUPPORTED"
	}
	return ""
}

// rpcFail 按线版本出错误应答：0.3＝既有形态（code＋message）；1.0＝规范 §9.5，另带 google.rpc.ErrorInfo
// 明细（data 数组；reason 取 A2A 错误类型名，domain 固定，metadata 给上下文）。
func rpcFail(id any, ver string, code int, msg string, meta map[string]string) map[string]any {
	if ver != Version10 {
		return rpcError(id, code, msg)
	}
	e := map[string]any{"code": code, "message": msg}
	if reason := reasonV10(code); reason != "" {
		info := map[string]any{"@type": "type.googleapis.com/google.rpc.ErrorInfo", "reason": reason, "domain": "a2a-protocol.org"}
		if len(meta) > 0 {
			info["metadata"] = meta
		}
		e["data"] = []map[string]any{info}
	}
	return map[string]any{"jsonrpc": "2.0", "id": id, "error": e}
}

// writeFail 写错误应答：legacy＝0.3 线格式的码（既有行为不变），v10＝1.0 线格式的码。
func writeFail(w http.ResponseWriter, id any, ver string, legacy, v10 int, msg string, meta map[string]string) {
	code := legacy
	if ver == Version10 {
		code = v10
	}
	writeJSON(w, http.StatusOK, rpcFail(id, ver, code, msg, meta))
}

// requestVersion 请求的协议版本：读 A2A-Version 头（缺省再看同名查询参数），取 Major.Minor。
// 空值按 0.3（规范 §3.6.2）；不支持返回 false 与原始版本串。
func requestVersion(r *http.Request) (string, bool) {
	raw := strings.TrimSpace(r.Header.Get("A2A-Version"))
	if raw == "" {
		raw = strings.TrimSpace(r.URL.Query().Get("A2A-Version"))
	}
	if raw == "" {
		return Version03, true
	}
	if v := NormalizeVersion(raw); v == Version03 || v == Version10 {
		return v, true
	}
	return raw, false
}

// v10OnlyOperations 1.0 规范里有、本端点没实现的其它操作（收到按 UnsupportedOperation 回，
// 而不是笼统的 MethodNotFound）。
var v10OnlyOperations = map[string]bool{
	"ListTasks": true, "SubscribeToTask": true,
	"CreateTaskPushNotificationConfig": true, "GetTaskPushNotificationConfig": true,
	"ListTaskPushNotificationConfigs": true, "DeleteTaskPushNotificationConfig": true,
	"GetExtendedAgentCard": true,
}

// HandleRPC POST /api/a2a/agents/{id}——JSON-RPC 2.0 入口。
func (s *Service) HandleRPC(w http.ResponseWriter, r *http.Request, agentID string) {
	agent, err := s.Store.GetAgent(agentID)
	if err != nil || agent == nil {
		writeJSON(w, http.StatusNotFound, rpcError(nil, -32600, "智能体不存在: "+agentID))
		return
	}
	var req rpcRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, rpcError(nil, -32700, "JSON 解析失败: "+err.Error()))
		return
	}
	ver, ok := requestVersion(r)
	if !ok {
		writeJSON(w, http.StatusOK, rpcFail(req.ID, Version10, errVersionNotSupported,
			fmt.Sprintf("A2A protocol version %s is not supported by this agent", ver),
			map[string]string{"requestedVersion": ver, "supportedVersions": strings.Join(SupportedVersions, ", ")}))
		return
	}
	// 宽松别名：没带版本头却用了 1.0 的方法名——客户端显然在说 1.0，按 1.0 的线格式应答
	if ver == Version03 && strings.TrimSpace(r.Header.Get("A2A-Version")) == "" &&
		strings.TrimSpace(r.URL.Query().Get("A2A-Version")) == "" && !isLegacyMethod(req.Method) {
		if req.Method == "SendMessage" || req.Method == "SendStreamingMessage" || req.Method == "GetTask" || req.Method == "CancelTask" || v10OnlyOperations[req.Method] {
			ver = Version10
		}
	}
	switch req.Method {
	case "message/send", "SendMessage":
		s.handleMessageSend(w, r, req, agent, ver)
	case "message/stream", "SendStreamingMessage":
		s.handleMessageStream(w, r, req, agent, ver)
	case "tasks/get", "GetTask":
		s.handleTasksGet(w, req, ver)
	case "tasks/cancel", "CancelTask":
		s.handleTasksCancel(w, r, req, ver)
	default:
		if ver == Version10 && v10OnlyOperations[req.Method] {
			writeFail(w, req.ID, ver, errMethodNotSupported, errUnsupportedOp, "方法未支持: "+req.Method, map[string]string{"operation": req.Method})
			return
		}
		writeJSON(w, http.StatusOK, rpcError(req.ID, errMethodNotSupported, "方法未支持: "+req.Method))
	}
}

// isLegacyMethod 0.3 时代的方法名。
func isLegacyMethod(m string) bool {
	switch m {
	case "message/send", "message/stream", "tasks/get", "tasks/cancel", "tasks/resubscribe",
		"tasks/pushNotificationConfig/set", "tasks/pushNotificationConfig/get", "tasks/pushNotificationConfig/list",
		"tasks/pushNotificationConfig/delete", "agent/getAuthenticatedExtendedCard":
		return true
	}
	return false
}

// sendParams 发送类请求的参数（两版线格式的并集：0.3 的 kind 判别字段与 1.0 的 configuration）。
type sendParams struct {
	Message struct {
		Role      string `json:"role"`
		Kind      string `json:"kind"`
		MessageID string `json:"messageId"`
		ContextID string `json:"contextId"`
		Parts     []struct {
			Kind string  `json:"kind"`
			Text *string `json:"text"`
		} `json:"parts"`
	} `json:"message"`
	Configuration struct {
		ReturnImmediately bool `json:"returnImmediately"` // 1.0：true＝建完任务立即返回；缺省＝等到终态或挂起态
		HistoryLength     *int `json:"historyLength"`
	} `json:"configuration"`
}

// text 文本 Part 的拼接（带不带 kind 判别字段都认——两版线格式同一读法）。
func (p *sendParams) text() string {
	var b strings.Builder
	for _, part := range p.Message.Parts {
		if part.Kind == "text" || part.Kind == "" {
			if part.Text != nil {
				b.WriteString(*part.Text)
			}
		}
	}
	return strings.TrimSpace(b.String())
}

// prepareSend 发送类请求的公共前置：解析参数→审批档闸门→定位或新建会话→会话级单运行闸。
// 任一步失败即写出错误应答并返回 ok=false。resuming＝会话挂起 ask_human，本次输入作答续跑。
func (s *Service) prepareSend(w http.ResponseWriter, req rpcRequest, agent *store.Agent, ver string) (p *sendParams, conv *store.Conversation, resuming, ok bool) {
	p = &sendParams{}
	if err := json.Unmarshal(req.Params, p); err != nil {
		writeFail(w, req.ID, ver, errInvalidParams, errInvalidParams, "params 解析失败: "+err.Error(), nil)
		return nil, nil, false, false
	}
	input := p.text()
	if input == "" {
		writeFail(w, req.ID, ver, errInvalidParams, errInvalidParams, "message.parts 缺 text 文本", nil)
		return nil, nil, false, false
	}
	// REQ-443/M239：审批档闸门——对外面无交互面，tool_approval≠off 预拒绝（沿 /mcp server
	// 模式先例；治「审批挂起等死 10min 按 failed 收场」）
	if agent.ToolApproval != "" && agent.ToolApproval != "off" {
		writeFail(w, req.ID, ver, errApprovalRequired, errUnsupportedOp,
			"该智能体开启工具审批（"+agent.ToolApproval+"），A2A 对外面无交互面不可委派（沿 /mcp 先例预拒绝）",
			map[string]string{"cause": "tool_approval_required", "tool_approval": agent.ToolApproval})
		return nil, nil, false, false
	}
	// contextId=平台会话 id：存在且归属本智能体则多轮延续，否则新建
	if cid := strings.TrimSpace(p.Message.ContextID); cid != "" {
		if c, gerr := s.Store.GetConversation(cid); gerr == nil && c != nil && c.Scope == "agent" && c.AgentID != nil && *c.AgentID == agent.ID {
			conv = c
		}
	}
	if conv == nil {
		c, cerr := s.Store.CreateConversation(&store.Conversation{
			Scope: "agent", AgentID: &agent.ID, Title: "[A2A] " + agent.Name,
		})
		if cerr != nil {
			writeJSON(w, http.StatusInternalServerError, rpcError(req.ID, -32603, "会话创建失败: "+cerr.Error()))
			return nil, nil, false, false
		}
		conv = c
	}
	// REQ-441/M237：会话级单运行闸——同 contextId 并发 send 双跑互踩（chat.IsRunning 判据注入）
	if s.Busy != nil && s.Busy(conv.ID) {
		writeFail(w, req.ID, ver, errConversationBusy, errUnsupportedOp,
			"会话已有进行中的任务（A2A 单会话串行），请待终态后重发", map[string]string{"cause": "conversation_busy"})
		return nil, nil, false, false
	}
	// REQ-443/M239：会话挂起 ask_human 时 input 作答——走 ResumeFunc 续跑（chat.Resume 管线）
	resuming = s.ResumeFunc != nil && s.pendingHumanQuestion(conv.ID) != ""
	return p, conv, resuming, true
}

// snapshot 取任务当前快照的副本（锁内拷贝——后台收尾在锁内改写字段，读方一律读副本）。
func (s *Service) snapshot(taskID string) (*Task, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tasks[taskID]
	if !ok || t == nil {
		return nil, false
	}
	cp := *t
	return &cp, true
}

// settle 后台执行的收尾：在锁内改写任务字段并落库（canceled 是终态——已被取消的任务不被覆写）。
// 返回是否改写。
func (s *Service) settle(taskID string, apply func(*Task)) bool {
	s.mu.Lock()
	cur, ok := s.tasks[taskID]
	if !ok || cur == nil || cur.State == "canceled" {
		s.mu.Unlock()
		return false
	}
	apply(cur)
	s.mu.Unlock()
	s.persistTask(cur)
	return true
}

// handleMessageSend 发送消息：text parts 拼接为用户输入——contextId 存在且会话在=多轮延续，
// 否则新建平台会话；任务后台执行。0.3 立即回 working 态（外部客户端任务查询轮询）；1.0 缺省阻塞
// 到终态或挂起态再回（规范 §3.2.2），returnImmediately=true 才立即返回；结果是 {task} 包装。
func (s *Service) handleMessageSend(w http.ResponseWriter, r *http.Request, req rpcRequest, agent *store.Agent, ver string) {
	p, conv, resuming, ok := s.prepareSend(w, req, agent, ver)
	if !ok {
		return
	}
	input := p.text()
	task := &Task{
		ID: store.NewID(), ContextID: conv.ID, AgentID: agent.ID,
		State: "working", Timestamp: a2aTime(time.Now()), done: make(chan struct{}),
	}
	s.mu.Lock()
	s.tasks[task.ID] = task
	s.evictTerminalLocked() // REQ-445/M241
	initial := *task        // 立即应答用的快照：后台收尾在锁内改写同一对象，读方不直接读 task
	s.mu.Unlock()
	s.persistTask(task) // REQ-387/M183：任务写穿落库（重启后任务查询可查）

	// 后台执行（0.3 的外部客户端靠任务查询轮询；沿 ai-draft 202 异步口径）——ctx 脱离请求生命周期
	//（message/send 响应返回后请求 ctx 即取消，任务必须独立存活）
	go func() {
		defer close(task.done)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		var text string
		var rerr error
		if resuming {
			text, rerr = s.ResumeFunc(ctx, conv, agent, store.NewID(), input)
		} else {
			text, rerr = s.RunFunc(ctx, conv, agent, store.NewID(), input)
		}
		// REQ-443/M239：ask_human 挂起→input-required 终态（问题文本外发——外部调用方
		// 可同 contextId 携答案再委派续跑；A2A 协议语义本为此设计）
		question := ""
		if rerr == nil {
			question = s.pendingHumanQuestion(conv.ID)
		}
		userMsgID := p.Message.MessageID
		if userMsgID == "" {
			userMsgID = "m-" + task.ID + "-user"
		}
		s.settle(task.ID, func(cur *Task) {
			cur.Timestamp = a2aTime(time.Now())
			switch {
			case rerr != nil:
				cur.State, cur.ErrorText = "failed", sanitizeExternalError(rerr.Error()) // REQ-444/M240 脱敏
			case question != "":
				cur.State, cur.ErrorText = "input-required", question
			default:
				cur.State, cur.ArtifactText = "completed", text
				cur.History = []map[string]any{
					{"role": "user", "messageId": userMsgID, "parts": []map[string]any{{"kind": "text", "text": input}}, "kind": "message"},
					{"role": "agent", "messageId": "m-" + task.ID + "-agent", "parts": []map[string]any{{"kind": "text", "text": text}}, "kind": "message"},
				}
			}
		})
	}()
	if ver == Version10 && !p.Configuration.ReturnImmediately {
		// 1.0 缺省阻塞：等到终态或挂起态再应答；客户端断连不影响后台执行（之后可经 GetTask 查询）
		select {
		case <-task.done:
		case <-time.After(sendBlockWait):
		case <-r.Context().Done():
			return
		}
		cur, found := s.snapshot(task.ID)
		if !found {
			cur = task
		}
		writeJSON(w, http.StatusOK, rpcResult(req.ID, sendResult(ver, applyHistoryLength(cur.taskJSON(ver), p.Configuration.HistoryLength))))
		return
	}
	// 立即返回（0.3 恒如此；1.0 仅 returnImmediately）——此时任务刚建立、没有可裁的 history
	writeJSON(w, http.StatusOK, rpcResult(req.ID, sendResult(ver, initial.taskJSON(ver))))
}

// sendResult 发送消息的应答：1.0＝SendMessageResponse（{task} 包装），0.3＝任务对象直出。
func sendResult(ver string, task map[string]any) map[string]any {
	if ver == Version10 {
		return map[string]any{"task": task}
	}
	return task
}

// handleMessageStream 流式订阅——SSE 流式应答（与 client SendStream wire 对偶）。运行**内联**于
// 请求生命周期（客户端断连即 r.Context() 取消——与发送的后台执行相反）：初始 working 快照 →
// 过程增量（500ms 节流）→ 终态。0.3 每条 data 行＝任务快照；1.0 首帧 task、其后 artifactUpdate／
// statusUpdate（规范 §6.2），终态帧后关流。canceled 守则沿 REQ-441。
func (s *Service) handleMessageStream(w http.ResponseWriter, r *http.Request, req rpcRequest, agent *store.Agent, ver string) {
	p, conv, resuming, ok := s.prepareSend(w, req, agent, ver)
	if !ok {
		return
	}
	input := p.text()
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, http.StatusOK, rpcError(req.ID, -32603, "传输层不支持流式（无 Flusher）"))
		return
	}
	task := &Task{
		ID: store.NewID(), ContextID: conv.ID, AgentID: agent.ID,
		State: "working", Timestamp: a2aTime(time.Now()),
	}
	s.mu.Lock()
	s.tasks[task.ID] = task
	s.evictTerminalLocked() // REQ-445/M241
	s.mu.Unlock()
	s.persistTask(task)

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	frame := func(kind string, t *Task) {
		var payload map[string]any
		if ver == Version10 {
			payload = streamFrameV10(kind, t)
		} else {
			payload = t.taskJSON(Version03)
		}
		data, _ := json.Marshal(rpcResult(req.ID, payload))
		_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
		flusher.Flush()
	}
	// 终态帧：1.0 是 statusUpdate，0.3 是任务快照
	finalFrame := func(t *Task) {
		if ver == Version10 {
			frame("status", t)
		} else {
			frame("task", t)
		}
	}
	frame("task", task)

	// 过程增量快照（节流 500ms；仅 working 态透出，终态由收尾统一发）
	var lastEmit time.Time
	progress := func(partial string) {
		now := time.Now()
		if now.Sub(lastEmit) < 500*time.Millisecond {
			return
		}
		lastEmit = now
		s.mu.Lock()
		if task.State == "working" {
			task.ArtifactText = partial
		}
		cur := *task
		s.mu.Unlock()
		if ver == Version10 {
			frame("artifact", &cur)
		} else {
			frame("task", &cur)
		}
	}

	ctx := r.Context() // 客户端断连即取消
	var text string
	var rerr error
	switch {
	case resuming: // REQ-443/M239：携答案续跑
		text, rerr = s.ResumeFunc(ctx, conv, agent, store.NewID(), input)
	case s.RunStreamFunc != nil:
		text, rerr = s.RunStreamFunc(ctx, conv, agent, store.NewID(), input, progress)
	default:
		text, rerr = s.RunFunc(ctx, conv, agent, store.NewID(), input)
	}
	question := ""
	if rerr == nil {
		question = s.pendingHumanQuestion(conv.ID)
	}
	userMsgID := p.Message.MessageID
	if userMsgID == "" {
		userMsgID = "m-" + task.ID + "-user"
	}
	s.mu.Lock()
	if task.State == "canceled" { // tasks/cancel 并发路径已落库——终态不被覆写（REQ-441 同守则）
		cur := *task
		s.mu.Unlock()
		finalFrame(&cur)
		return
	}
	task.Timestamp = a2aTime(time.Now())
	switch {
	case rerr != nil:
		task.State, task.ErrorText = "failed", sanitizeExternalError(rerr.Error()) // REQ-444/M240 脱敏
	case question != "":
		task.State, task.ErrorText = "input-required", question // REQ-443/M239：ask_human 挂起→input-required
	default:
		task.State, task.ArtifactText = "completed", text
		task.History = []map[string]any{
			{"role": "user", "messageId": userMsgID, "parts": []map[string]any{{"kind": "text", "text": input}}, "kind": "message"},
			{"role": "agent", "messageId": "m-" + task.ID + "-agent", "parts": []map[string]any{{"kind": "text", "text": text}}, "kind": "message"},
		}
	}
	cur := *task
	s.mu.Unlock()
	s.persistTask(task)
	if ver == Version10 && cur.State == "completed" && cur.ArtifactText != "" {
		frame("artifact", &cur) // 最终产物（lastChunk）
	}
	finalFrame(&cur)
}

// sanitizeExternalError REQ-444/M240：对外错误脱敏——内部细节（文件路径/.go 行号）不外泄，
// 概要保留（截 200 字符）。仅用于 failed 任务 ErrorText；input-required 问题文本是对外语义不脱敏。
func sanitizeExternalError(msg string) string {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return msg
	}
	msg = extPathRe.ReplaceAllString(msg, "〈内部路径〉")
	msg = extLineRe.ReplaceAllString(msg, "内部代码位置")
	if len(msg) > 200 {
		msg = msg[:200] + "…"
	}
	return msg
}

var (
	extPathRe = regexp.MustCompile(`(?:/[\w.\-]+){2,}|[A-Za-z]:\\[\\\w.\-]+`)
	extLineRe = regexp.MustCompile(`[\w.\-]+\.go:\d+`)
)

// evictTerminalLocked REQ-445/M241：终态任务 map 淘汰（>240 清至 200——working/submitted 永不
// 淘汰；历史终态任务经 DB 回读仍可查）。调用方须持 mu。
func (s *Service) evictTerminalLocked() {
	if len(s.tasks) <= 240 {
		return
	}
	over := len(s.tasks) - 200
	doomed := make([]string, 0, over)
	for id, t := range s.tasks {
		if over <= 0 {
			break
		}
		switch t.State {
		case "completed", "failed", "canceled", "rejected", "input-required":
			doomed = append(doomed, id)
			over--
		}
	}
	for _, id := range doomed {
		delete(s.tasks, id)
	}
}

// pendingHumanQuestion REQ-443/M239：会话中断态中的 ask_human 追问文本（""=无挂起）——
// input-required 生产与答案续跑判定的共用判据。
func (s *Service) pendingHumanQuestion(convID string) string {
	c, err := s.Store.GetConversation(convID)
	if err != nil || c == nil || strings.TrimSpace(c.InterruptState) == "" {
		return ""
	}
	var st struct {
		Kind     string   `json:"kind"`
		Question string   `json:"question"`
		Choices  []string `json:"choices"`
	}
	if json.Unmarshal([]byte(c.InterruptState), &st) != nil || st.Kind != "ask_human" {
		return ""
	}
	q := st.Question
	if len(st.Choices) > 0 {
		q += "（可选：" + strings.Join(st.Choices, " / ") + "）"
	}
	return q
}

// persistTask REQ-387/M183：任务写穿落库（旁路失败仅日志不阻断响应）。
func (s *Service) persistTask(t *Task) {
	if s.Store == nil {
		return
	}
	if err := s.Store.UpsertA2ATask(&store.A2ATaskRow{
		ID: t.ID, ContextID: t.ContextID, AgentID: t.AgentID, State: t.State, Timestamp: t.Timestamp,
		Payload: store.MarshalA2APayload(store.A2APayload{ArtifactText: t.ArtifactText, ErrorText: t.ErrorText, History: t.History}),
	}); err != nil {
		log.Printf("[a2a] 任务落库失败 %s: %v", t.ID, err)
	}
}

// loadTask 进程内任务或落库行的回读（REQ-387/M183：重启后终态任务可查；REQ-445/M241：仅非终态回插
// map——终态走 DB 每查，防 map 回涨）。
func (s *Service) loadTask(id string) *Task {
	if t, ok := s.snapshot(id); ok {
		return t
	}
	row, err := s.Store.GetA2ATask(id)
	if err != nil || row == nil {
		return nil
	}
	var pl store.A2APayload
	_ = json.Unmarshal([]byte(row.Payload), &pl)
	t := &Task{ID: row.ID, ContextID: row.ContextID, AgentID: row.AgentID,
		State: row.State, Timestamp: row.Timestamp,
		ArtifactText: pl.ArtifactText, ErrorText: pl.ErrorText, History: pl.History}
	s.mu.Lock()
	if t.State == "working" || t.State == "submitted" {
		s.tasks[t.ID] = t
	}
	s.mu.Unlock()
	return t
}

// handleTasksGet 任务查询：任务快照（终态附 artifacts+history）。GetTask 的 historyLength 裁剪 history。
func (s *Service) handleTasksGet(w http.ResponseWriter, req rpcRequest, ver string) {
	var p struct {
		ID            string `json:"id"`
		HistoryLength *int   `json:"historyLength"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil || strings.TrimSpace(p.ID) == "" {
		writeFail(w, req.ID, ver, errInvalidParams, errInvalidParams, "tasks/get 需 id", nil)
		return
	}
	t := s.loadTask(p.ID)
	if t == nil {
		writeFail(w, req.ID, ver, errTaskNotFound, errTaskNotFound, "task 不存在（或服务重启丢进程内任务映射——请重新委派）", map[string]string{"taskId": p.ID})
		return
	}
	writeJSON(w, http.StatusOK, rpcResult(req.ID, applyHistoryLength(t.taskJSON(ver), p.HistoryLength)))
}

// handleTasksCancel 任务取消：working 态经 chat.Stop 打断→canceled；终态任务回 TaskNotCancelable。
func (s *Service) handleTasksCancel(w http.ResponseWriter, r *http.Request, req rpcRequest, ver string) {
	var p struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil || strings.TrimSpace(p.ID) == "" {
		writeFail(w, req.ID, ver, errInvalidParams, errInvalidParams, "tasks/cancel 需 id", nil)
		return
	}
	t := s.loadTask(p.ID)
	if t == nil {
		writeFail(w, req.ID, ver, errTaskNotFound, errTaskNotFound, "task 不存在（或服务重启丢进程内任务映射——请重新委派）", map[string]string{"taskId": p.ID})
		return
	}
	if t.State != "working" && t.State != "submitted" {
		writeFail(w, req.ID, ver, errTaskNotCancelable, errTaskNotCancelable, "task 已终态（"+t.State+"），不可取消", nil)
		return
	}
	// chat.Stop 以会话为粒度打断（api 装配注入；未注入=任务跑完自然终态）
	if s.Stop != nil {
		s.Stop(t.ContextID)
	}
	s.mu.Lock()
	cur := s.tasks[t.ID]
	if cur == nil {
		cur = t
		s.tasks[t.ID] = cur
	}
	if cur.State != "working" && cur.State != "submitted" {
		// 打断期间后台已收尾——如实报不可取消
		s.mu.Unlock()
		writeFail(w, req.ID, ver, errTaskNotCancelable, errTaskNotCancelable, "task 已终态（"+cur.State+"），不可取消", nil)
		return
	}
	cur.State = "canceled"
	cur.Timestamp = a2aTime(time.Now())
	cp := *cur
	s.mu.Unlock()
	s.persistTask(cur) // REQ-441/M237：cancel 写穿（重启对账不再 working→failed 语义漂移）
	writeJSON(w, http.StatusOK, rpcResult(req.ID, cp.taskJSON(ver)))
}

// ---- 共用 ----

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// AgentsExposed 平台级发现面（非 A2A 规范件）：可被委派的智能体清单+各自卡片地址。
// REQ-434/M230：扩成员目录透出——外部成员（kind=cli/a2a 连接器授权面）与协作拓扑元数据
// 一并透出（外部智能体反向发现平台资产；与 ANS 类通用 registry 区隔=仅平台自身端点增强）。
func (s *Service) AgentsExposed(w http.ResponseWriter, _ *http.Request) {
	agents, err := s.Store.ListAgents()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	out := make([]map[string]any, 0, len(agents))
	externalMembers := make([]map[string]any, 0)
	topology := map[string]any{}
	for _, a := range agents {
		out = append(out, map[string]any{
			"id": a.ID, "name": a.Name, "is_builtin": a.IsBuiltin,
			"card_url": fmt.Sprintf("%s/api/a2a/agents/%s/.well-known/agent-card.json", s.BaseURL, a.ID),
			"endpoint": fmt.Sprintf("%s/api/a2a/agents/%s", s.BaseURL, a.ID),
		})
		// REQ-434：成员目录——外部成员（连接器授权）随智能体透出（kind/名称/端点元数据；
		// 凭据/配置细节不透出——只读目录形态）
		for _, cid := range a.Connectors {
			c, cerr := s.Store.GetConnector(cid)
			if cerr != nil || c == nil {
				continue
			}
			if c.Kind != "cli" && c.Kind != "a2a" {
				continue
			}
			entry := map[string]any{
				"agent_id": a.ID, "agent_name": a.Name,
				"connector_id": c.ID, "connector_name": c.Name,
				"kind": c.Kind, "status": c.Status,
			}
			if c.Kind == "a2a" {
				if u, ok := c.Config["url"].(string); ok {
					entry["endpoint"] = u
				}
			} else {
				if b, ok := c.Config["backend"].(string); ok {
					entry["backend"] = b
				}
			}
			externalMembers = append(externalMembers, entry)
		}
		// REQ-434：协作拓扑元数据（协调者+成员清单——反向发现「该智能体在哪个团队」）
		projects, perr := s.Store.ListProjects()
		if perr == nil {
			topoList := make([]map[string]any, 0)
			for _, pr := range projects {
				members, merr := s.Store.ListProjectAgents(pr.ID)
				if merr != nil {
					continue
				}
				for _, pm := range members {
					if pm.AgentID == a.ID {
						entry := map[string]any{"project_id": pr.ID, "project_name": pr.Name, "role": pm.Role}
						topoList = append(topoList, entry)
						break
					}
				}
			}
			if len(topoList) > 0 {
				topology[a.ID] = topoList
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"agents": out, "count": len(out),
		"protocol": "A2A 0.3/1.0（JSON-RPC 绑定，按 A2A-Version 头协商；REQ-369/659）",
		// REQ-434/M230：成员目录与拓扑透出（只读；凭据/配置细节不透出）
		"external_members": externalMembers,
		"external_count":   len(externalMembers),
		"topology":         topology,
	})
}

// HandleCard GET /api/a2a/agents/{id}/.well-known/agent-card.json。
func (s *Service) HandleCard(w http.ResponseWriter, _ *http.Request, agentID string) {
	agent, err := s.Store.GetAgent(agentID)
	if err != nil || agent == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "智能体不存在: " + agentID})
		return
	}
	writeJSON(w, http.StatusOK, s.AgentCard(agent))
}
