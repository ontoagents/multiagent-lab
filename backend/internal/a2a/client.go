// Package a2a — REQ-416/M212：A2A 委派客户端（协议面 client 侧补齐，此前仅 server 单向）。
// 外部 A2A 智能体经 Agent Card 发现（真握手）+ 发送消息 + 任务查询轮询至终态。
// 诚实边界（与 server 端 capabilities 对称）：无 SubscribeToTask 订阅（纯轮询）、纯文本单模态
// （text parts）、无 pushNotification 配置——协作面按「外部成员」如实标注。
//
// REQ-659-ae9c/M467-ae9c：版本感知——按对端卡片的 supportedInterfaces 选定端点与协议版本，每个请求
// 显式带 A2A-Version；0.3 与 1.0 两套线格式（方法名、消息与任务形态）解析到同一个 RemoteTask。
package a2a

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// CardSkill Agent Card 技能条目（合成协作面工具描述用）。
type CardSkill struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Tags        []string `json:"tags"`
}

// AgentInterface 卡片里的一组「地址＋协议绑定＋协议版本」（1.0 卡片 supportedInterfaces 的条目）。
type AgentInterface struct {
	URL             string `json:"url"`
	ProtocolBinding string `json:"protocolBinding"`
	ProtocolVersion string `json:"protocolVersion"`
	Tenant          string `json:"tenant,omitempty"`
}

// AgentCard 远端 Agent Card（注册握手入库的最小面；全卡另存 CardJSON）。旧字段（url／protocolVersion／
// preferredTransport）与 1.0 的 supportedInterfaces 都收——选接口见 SelectInterface。
type AgentCard struct {
	Name                string           `json:"name"`
	Description         string           `json:"description"`
	URL                 string           `json:"url"`
	ProtocolVersion     string           `json:"protocolVersion"`
	PreferredTransport  string           `json:"preferredTransport"`
	SupportedInterfaces []AgentInterface `json:"supportedInterfaces"`
	Tenant              string           `json:"tenant,omitempty"`
	Skills              []CardSkill      `json:"skills"`
	Capabilities        struct {         // REQ-429/M225：能力画像（streaming=流式在环性）
		Streaming bool `json:"streaming"`
	} `json:"capabilities"`
	Properties map[string]any `json:"properties"` // REQ-429/M225：对端自定义属性（成本档等如实透出）
}

// SelectInterface 按卡片的 supportedInterfaces 选接口（规范 §8.3.2：按声明顺序取第一个本平台支持的
// 绑定与版本）。没有 supportedInterfaces 的旧卡片按 0.3 处理——旧字段 url 即端点，其 protocolVersion
// 取值不作数（只有 0.3 用旧卡片形态；本平台自己此前也错标过 1.0）。
func (c *AgentCard) SelectInterface() (it AgentInterface, ok bool) {
	if len(c.SupportedInterfaces) == 0 {
		if strings.TrimSpace(c.URL) == "" {
			return AgentInterface{}, false
		}
		return AgentInterface{URL: c.URL, ProtocolBinding: "JSONRPC", ProtocolVersion: Version03}, true
	}
	for _, cur := range c.SupportedInterfaces {
		if !strings.EqualFold(strings.TrimSpace(cur.ProtocolBinding), "JSONRPC") {
			continue
		}
		ver := NormalizeVersion(cur.ProtocolVersion)
		if ver != Version10 && ver != Version03 {
			continue
		}
		cur.URL, cur.ProtocolVersion = strings.TrimSpace(cur.URL), ver
		if cur.URL == "" {
			cur.URL = c.URL
		}
		return cur, true
	}
	return AgentInterface{}, false
}

// Transport 卡片的传输形态标签（接口声明优先，其次旧字段，缺省 JSONRPC）。
func (c *AgentCard) Transport() string {
	for _, it := range c.SupportedInterfaces {
		if b := strings.TrimSpace(it.ProtocolBinding); b != "" {
			return b
		}
	}
	if c.PreferredTransport == "" {
		return "JSONRPC"
	}
	return c.PreferredTransport
}

// Versions 卡片声明的协议版本（成员画像展示用）：接口声明的去重拼接，旧卡片取 protocolVersion。
func (c *AgentCard) Versions() string {
	seen := map[string]bool{}
	var out []string
	for _, it := range c.SupportedInterfaces {
		v := strings.TrimSpace(it.ProtocolVersion)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	if len(out) > 0 {
		return strings.Join(out, "/")
	}
	return c.ProtocolVersion
}

// Negotiated 装配期协商结果：端点、协议版本，及卡片接口声明的 tenant（声明了就必须随请求带上）。
type Negotiated struct {
	Endpoint string
	Version  string
	Tenant   string
	// Foreign 卡片的接口地址与配置端点不同源——没有采用：认证头是配给配置端点的，不随卡片转向别处。
	// Endpoint 仍是配置端点，版本照卡片的用（卡片本就是配置端点发出来的）。
	Foreign bool
}

// Negotiate 由卡片原文定端点与协议版本（装配期用）。卡片可解析且选得出接口→用之；否则（没有卡片，
// 或对端声明的绑定与版本本平台都不支持）回落配置端点＋0.3——对端实际说什么由运行时应答如实暴露。
// incompatible＝卡片声明了接口但没有本平台支持的（装配层据此提示）。
func Negotiate(cardJSON, fallbackEndpoint string) (n Negotiated, incompatible bool) {
	n = Negotiated{Endpoint: fallbackEndpoint, Version: Version03}
	if strings.TrimSpace(cardJSON) == "" {
		return n, false
	}
	var card AgentCard
	if json.Unmarshal([]byte(cardJSON), &card) != nil {
		return n, false
	}
	it, ok := card.SelectInterface()
	if !ok {
		return n, len(card.SupportedInterfaces) > 0
	}
	if len(card.SupportedInterfaces) == 0 {
		return n, false // 旧卡片：0.3＋配置端点（既有行为不变，卡片的 url 不参与）
	}
	n = Negotiated{Endpoint: it.URL, Version: it.ProtocolVersion, Tenant: strings.TrimSpace(it.Tenant)}
	if fallbackEndpoint != "" && !sameOrigin(it.URL, fallbackEndpoint) {
		n.Endpoint, n.Foreign = fallbackEndpoint, true
	}
	return n, false
}

// sameOrigin 两个地址是否同源（协议与主机含端口都相同；解析不了的按不同源）。
func sameOrigin(a, b string) bool {
	ua, ea := url.Parse(strings.TrimSpace(a))
	ub, eb := url.Parse(strings.TrimSpace(b))
	if ea != nil || eb != nil || ua.Host == "" || ub.Host == "" {
		return false
	}
	return strings.EqualFold(ua.Scheme, ub.Scheme) && strings.EqualFold(ua.Host, ub.Host)
}

// RemoteTask 远端任务快照（任务查询轮询／流式帧合并的产物）。
type RemoteTask struct {
	ID           string           `json:"id"`
	ContextID    string           `json:"contextId"`
	State        string           `json:"state"`
	ArtifactText string           // artifacts text parts 拼接
	ErrorText    string           // status.message / 终态错误
	History      []HistoryMessage // REQ-428/M224：任务消息历史（role+text parts 拼接；过程转译源）
	// Append 仅流式产物帧：true＝本次文本要追加到此前产物之后（规范 TaskArtifactUpdateEvent.append）
	Append bool `json:"-"`
}

// HistoryMessage 任务历史单条消息（A2A Message：role=agent|user；text parts 拼接）。
type HistoryMessage struct {
	Role string
	Text string
}

// Client 版本感知的委派客户端：Endpoint＋认证头＋协议版本（"" 与 "0.3" 同义——只认旧卡片形态的对端）。
type Client struct {
	Endpoint string
	Headers  map[string]string
	Version  string
	Tenant   string // 卡片接口声明的 tenant（规范：声明了就必须随请求带上）
}

// NewClient 按协商结果构造；版本不是 1.0 的一律按 0.3。
func NewClient(n Negotiated, headers map[string]string) *Client {
	if n.Version != Version10 {
		n.Version = Version03
	}
	return &Client{Endpoint: n.Endpoint, Headers: headers, Version: n.Version, Tenant: n.Tenant}
}

// cardCandidates 连接目标的卡地址候选序（REQ-675-b1a2/M485：多形态兼容）。
//   - 显式卡地址——地址已以 /agent-card.json 结尾（含 /.well-known/agent-card.json 惯例
//     形态）→ 原样直用，不再推导；
//   - 其余按 A2A 惯例 well-known 优先，404 时回退实现变体 <endpoint>/agent-card.json
//     （第三方实现如 dsh @hanphone/dsh-a2a 的卡路径无 well-known 前缀）。
func cardCandidates(endpoint string) []string {
	e := strings.TrimRight(strings.TrimSpace(endpoint), "/")
	if strings.HasSuffix(e, "/agent-card.json") {
		return []string{e}
	}
	return []string{e + "/.well-known/agent-card.json", e + "/agent-card.json"}
}

// FetchAgentCard 注册握手：按候选序拉取并解析 Agent Card（不可达/非卡片结构即失败——注册闸门）。
// 请求带 A2A-Version（本平台两个版本都支持，声明最新的；调用方显式给过的头不覆盖）。
// 回退语义：仅 404 与「200 但非卡片结构」推进下一候选；其余状态（401/500 等）说明路径已
// 命中，如实报错不回退；网络层失败与路径无关，同样不回退。
func FetchAgentCard(ctx context.Context, endpoint string, headers map[string]string, timeout time.Duration) (*AgentCard, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var misses []string
	for _, u := range cardCandidates(endpoint) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, nil, fmt.Errorf("卡地址构造失败: %w", err)
		}
		req.Header.Set("A2A-Version", Version10)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return nil, nil, fmt.Errorf("agent card 不可达: %w", err)
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			misses = append(misses, fmt.Sprintf("%s → HTTP 404", u))
			continue
		}
		if resp.StatusCode != http.StatusOK {
			msg := string(raw)
			if len(msg) > 512 {
				msg = msg[:512]
			}
			return nil, nil, fmt.Errorf("agent card 拉取失败（HTTP %d）: %s", resp.StatusCode, strings.TrimSpace(msg))
		}
		var card AgentCard
		if err := json.Unmarshal(raw, &card); err != nil || strings.TrimSpace(card.Name) == "" {
			misses = append(misses, fmt.Sprintf("%s → 非 A2A 卡片结构", u))
			continue
		}
		return &card, raw, nil
	}
	return nil, nil, fmt.Errorf("agent card 拉取失败——候选卡地址均未命中: %s", strings.Join(misses, "；"))
}

// rpc JSON-RPC 2.0 调用（与 server 端同形态；error 响应转 Go error）。每个请求显式带 A2A-Version。
func (c *Client) rpc(ctx context.Context, method string, params any) (json.RawMessage, error) {
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("A2A-Version", c.Version)
	for k, v := range c.Headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("A2A 端点不可达: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("A2A 响应读取失败: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("A2A 端点 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("A2A 响应非 JSON-RPC 形态: %w", err)
	}
	if out.Error != nil {
		return nil, fmt.Errorf("A2A 错误 %d: %s", out.Error.Code, out.Error.Message)
	}
	return out.Result, nil
}

// ---- 线格式解析（两版同一套读法）----

// wirePart 线上的一个 Part：0.3 带 kind 判别字段，1.0 按成员判别（有 text 即文本）——只取文本。
type wirePart struct {
	Kind string  `json:"kind"`
	Text *string `json:"text"`
}

func (p wirePart) text() string {
	if (p.Kind != "" && p.Kind != "text") || p.Text == nil {
		return ""
	}
	return *p.Text
}

// wireMessage 线上的一个 Message（role 两版都认：user／ROLE_USER）。
type wireMessage struct {
	Role  string     `json:"role"`
	Parts []wirePart `json:"parts"`
}

func (m wireMessage) text() string {
	var b strings.Builder
	for _, p := range m.Parts {
		b.WriteString(p.text())
	}
	return b.String()
}

// normRole 角色归一：ROLE_USER／user → user。
func normRole(r string) string {
	return strings.ToLower(strings.TrimPrefix(strings.TrimSpace(r), "ROLE_"))
}

// normState 状态归一：TASK_STATE_INPUT_REQUIRED → input-required（0.3 的 kebab-case 原样）。
func normState(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "TASK_STATE_") {
		return strings.ToLower(strings.ReplaceAll(strings.TrimPrefix(s, "TASK_STATE_"), "_", "-"))
	}
	return s
}

// decodeTask 任务对象（两版线形态的并集读法）→ RemoteTask。
func decodeTask(raw json.RawMessage) (*RemoteTask, error) {
	var t struct {
		ID        string `json:"id"`
		ContextID string `json:"contextId"`
		Status    struct {
			State   string       `json:"state"`
			Message *wireMessage `json:"message"`
		} `json:"status"`
		Artifacts []struct {
			Parts []wirePart `json:"parts"`
		} `json:"artifacts"`
		History []wireMessage `json:"history"`
	}
	if err := json.Unmarshal(raw, &t); err != nil {
		return nil, fmt.Errorf("task 解析失败: %w", err)
	}
	rt := &RemoteTask{ID: t.ID, ContextID: t.ContextID, State: normState(t.Status.State)}
	var b strings.Builder
	for _, a := range t.Artifacts {
		for _, p := range a.Parts {
			b.WriteString(p.text())
		}
	}
	rt.ArtifactText = b.String()
	if t.Status.Message != nil {
		rt.ErrorText = strings.TrimSpace(t.Status.Message.text())
	}
	// REQ-428/M224：任务消息历史转译源（role+text parts 拼接，顺序保留供过程回放）
	for _, h := range t.History {
		rt.History = append(rt.History, HistoryMessage{Role: normRole(h.Role), Text: h.text()})
	}
	return rt, nil
}

// decodeResult 对一段 result 解码：任务（直出，或 1.0 SendMessage 的 {task} 包装）、直接消息、流式帧。
// 返回 kind＝task／message／status／artifact（流式帧里的状态与产物更新）。流式帧的包装名以规范正文
// 与 proto 为准（statusUpdate／artifactUpdate），迁移说明里的旧名（taskStatusUpdate／taskArtifactUpdate）
// 也认。
func decodeResult(result json.RawMessage) (rt *RemoteTask, kind string, err error) {
	var w struct {
		Task               *json.RawMessage `json:"task"`
		Message            *json.RawMessage `json:"message"`
		StatusUpdate       *json.RawMessage `json:"statusUpdate"`
		TaskStatusUpdate   *json.RawMessage `json:"taskStatusUpdate"`
		ArtifactUpdate     *json.RawMessage `json:"artifactUpdate"`
		TaskArtifactUpdate *json.RawMessage `json:"taskArtifactUpdate"`
	}
	if err := json.Unmarshal(result, &w); err != nil {
		return nil, "", fmt.Errorf("A2A result 解析失败: %w", err)
	}
	switch {
	case w.Task != nil:
		rt, err := decodeTask(*w.Task)
		return rt, "task", err
	case w.StatusUpdate != nil || w.TaskStatusUpdate != nil:
		var e struct {
			TaskID  string `json:"taskId"`
			Context string `json:"contextId"`
			Status  struct {
				State   string       `json:"state"`
				Message *wireMessage `json:"message"`
			} `json:"status"`
		}
		raw := w.StatusUpdate
		if raw == nil {
			raw = w.TaskStatusUpdate
		}
		if err := json.Unmarshal(*raw, &e); err != nil {
			return nil, "", fmt.Errorf("statusUpdate 解析失败: %w", err)
		}
		rt := &RemoteTask{ID: e.TaskID, ContextID: e.Context, State: normState(e.Status.State)}
		if e.Status.Message != nil {
			rt.ErrorText = strings.TrimSpace(e.Status.Message.text())
		}
		return rt, "status", nil
	case w.ArtifactUpdate != nil || w.TaskArtifactUpdate != nil:
		var e struct {
			TaskID   string `json:"taskId"`
			Context  string `json:"contextId"`
			Artifact struct {
				Parts []wirePart `json:"parts"`
			} `json:"artifact"`
			Append bool `json:"append"`
		}
		raw := w.ArtifactUpdate
		if raw == nil {
			raw = w.TaskArtifactUpdate
		}
		if err := json.Unmarshal(*raw, &e); err != nil {
			return nil, "", fmt.Errorf("artifactUpdate 解析失败: %w", err)
		}
		var b strings.Builder
		for _, p := range e.Artifact.Parts {
			b.WriteString(p.text())
		}
		return &RemoteTask{ID: e.TaskID, ContextID: e.Context, State: "working", ArtifactText: b.String(), Append: e.Append}, "artifact", nil
	case w.Message != nil:
		var m wireMessage
		if err := json.Unmarshal(*w.Message, &m); err != nil {
			return nil, "", fmt.Errorf("message 解析失败: %w", err)
		}
		return &RemoteTask{State: "completed", ArtifactText: m.text()}, "message", nil
	default:
		rt, err := decodeTask(result)
		return rt, "task", err
	}
}

// messageParams 发送请求里的 message（按版本出线形态：0.3 带 kind 判别字段与 kebab-case 角色，
// 1.0 无 kind、ROLE_USER）。
func (c *Client) messageParams(task string) map[string]any {
	part := map[string]any{"text": task}
	role := "ROLE_USER"
	if c.Version == Version03 {
		part["kind"] = "text"
		role = "user"
	}
	m := map[string]any{
		"role":      role,
		"messageId": fmt.Sprintf("m-%d", time.Now().UnixNano()),
		"parts":     []map[string]any{part},
	}
	if c.Version == Version03 {
		m["kind"] = "message"
	}
	return m
}

// sendRequest 发送请求的 params（1.0＝SendMessageRequest：message＋tenant）。
func (c *Client) sendRequest(task string) map[string]any {
	req := map[string]any{"message": c.messageParams(task)}
	if c.Version == Version10 && c.Tenant != "" {
		req["tenant"] = c.Tenant
	}
	return req
}

// SendStream 流式订阅委派（对端 capabilities.streaming=true 时替代纯轮询）——每条 SSE data 为
// JSON-RPC 响应，逐帧合并回调 onEvent（过程转译源），终态返回。0.3 每帧是任务快照；1.0 首帧 task、
// 其后 statusUpdate／artifactUpdate 合并成同一个任务。对端不支持/中途失败由调用方回落 send+轮询。
func (c *Client) SendStream(ctx context.Context, task string, onEvent func(*RemoteTask)) (*RemoteTask, error) {
	method := "message/stream"
	if c.Version == Version10 {
		method = "SendStreamingMessage"
	}
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": time.Now().UnixNano(), "method": method, "params": c.sendRequest(task)})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("A2A-Version", c.Version)
	for k, v := range c.Headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		return nil, fmt.Errorf("对端不支持 message/stream（HTTP %d %s）", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	var cur, final *RemoteTask
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" || payload == "[DONE]" {
			continue
		}
		var env struct {
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(payload), &env) != nil {
			continue
		}
		if env.Error != nil {
			return final, fmt.Errorf("message/stream 错误: %s", env.Error.Message)
		}
		rt, kind, derr := decodeResult(env.Result)
		if derr != nil || rt == nil {
			continue
		}
		switch {
		case c.Version == Version10 && (kind == "status" || kind == "artifact"):
			// 流式帧：合并进当前任务（产物 append 语义沿规范；状态帧带来终态与状态消息）
			if cur == nil {
				cur = &RemoteTask{ID: rt.ID, ContextID: rt.ContextID, State: "working"}
			}
			if rt.ID != "" {
				cur.ID = rt.ID
			}
			if rt.ContextID != "" {
				cur.ContextID = rt.ContextID
			}
			if kind == "artifact" {
				if rt.Append {
					cur.ArtifactText += rt.ArtifactText
				} else {
					cur.ArtifactText = rt.ArtifactText
				}
			} else {
				cur.State = rt.State
				if rt.ErrorText != "" {
					cur.ErrorText = rt.ErrorText
				}
			}
		default:
			// 0.3 的任务快照／1.0 的首帧 task／直接消息
			cur = rt
		}
		snap := *cur
		if onEvent != nil {
			onEvent(&snap)
		}
		final = &snap
		if done, _ := taskTerminal(cur.State); done {
			break
		}
	}
	if final == nil {
		return nil, fmt.Errorf("message/stream 无任务快照返回")
	}
	return final, nil
}

// Send 发送消息委派：0.3 立即回任务（通常 working 态；终态经 AwaitTerminal 轮询）；1.0 的对端缺省
// 阻塞到终态或挂起态才回（returnImmediately 才立即）——两种应答同一读法。阻塞期间拿不到任务 id，
// 中途放弃时无从取消远端任务；要「先拿 id 再轮询」用 SendImmediate。
func (c *Client) Send(ctx context.Context, task string) (*RemoteTask, error) {
	return c.send(ctx, task, false)
}

// SendImmediate 发送并立即返回（1.0 带 returnImmediately；0.3 的发送本就立即返回）——拿到任务 id 后
// 由调用方轮询（AwaitTerminal），中途放弃时可取消（CancelTask）。
func (c *Client) SendImmediate(ctx context.Context, task string) (*RemoteTask, error) {
	return c.send(ctx, task, true)
}

func (c *Client) send(ctx context.Context, task string, immediate bool) (*RemoteTask, error) {
	method := "message/send"
	if c.Version == Version10 {
		method = "SendMessage"
	}
	params := c.sendRequest(task)
	if immediate && c.Version == Version10 {
		params["configuration"] = map[string]any{"returnImmediately": true}
	}
	result, err := c.rpc(ctx, method, params)
	if err != nil {
		return nil, err
	}
	rt, _, err := decodeResult(result)
	return rt, err
}

// TasksGet 单次任务快照。
func (c *Client) TasksGet(ctx context.Context, taskID string) (*RemoteTask, error) {
	method := "tasks/get"
	if c.Version == Version10 {
		method = "GetTask"
	}
	result, err := c.rpc(ctx, method, map[string]any{"id": taskID})
	if err != nil {
		return nil, err
	}
	rt, _, err := decodeResult(result)
	return rt, err
}

// CancelTask 远端任务取消（best-effort——委派超时/打断时止住远端白跑；
// 远端已终态回 TaskNotCancelable 属正常响应不放大）。
func (c *Client) CancelTask(ctx context.Context, taskID string) error {
	method := "tasks/cancel"
	if c.Version == Version10 {
		method = "CancelTask"
	}
	_, err := c.rpc(ctx, method, map[string]any{"id": taskID})
	return err
}

// AwaitTerminal 轮询至终态（interval 上钳 30s 下钳 200ms；ctx 取消/超时即停）。
func (c *Client) AwaitTerminal(ctx context.Context, taskID string, interval time.Duration) (*RemoteTask, error) {
	if interval < 200*time.Millisecond {
		interval = 200 * time.Millisecond
	}
	if interval > 30*time.Second {
		interval = 30 * time.Second
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	var last *RemoteTask
	for {
		rt, err := c.TasksGet(ctx, taskID)
		if err != nil {
			return nil, err
		}
		last = rt
		done, failed := taskTerminal(rt.State)
		if done {
			if failed {
				detail := rt.ErrorText
				if detail == "" {
					detail = "远端任务终态 " + rt.State
				}
				return rt, fmt.Errorf("远端任务 %s（%s）", rt.State, detail)
			}
			return rt, nil
		}
		select {
		case <-ctx.Done():
			return last, fmt.Errorf("等待远端任务终态中断: %w", ctx.Err())
		case <-tick.C:
		}
	}
}

// ---- 不带卡片信息的便捷入口（按 0.3，显式带 A2A-Version: 0.3）——既有调用面保持不变 ----

// Send message/send 委派（立即回任务——通常 working 态；终态经 AwaitTerminal 轮询）。
func Send(ctx context.Context, endpoint string, headers map[string]string, task string) (*RemoteTask, error) {
	return NewClient(Negotiated{Endpoint: endpoint}, headers).Send(ctx, task)
}

// SendStream 流式订阅委派的便捷入口（0.3）。
func SendStream(ctx context.Context, endpoint string, headers map[string]string, task string, onEvent func(*RemoteTask)) (*RemoteTask, error) {
	return NewClient(Negotiated{Endpoint: endpoint}, headers).SendStream(ctx, task, onEvent)
}

// TasksGet 单次任务快照的便捷入口（0.3）。
func TasksGet(ctx context.Context, endpoint string, headers map[string]string, taskID string) (*RemoteTask, error) {
	return NewClient(Negotiated{Endpoint: endpoint}, headers).TasksGet(ctx, taskID)
}

// CancelTask 远端任务取消的便捷入口（0.3）。
func CancelTask(ctx context.Context, endpoint string, headers map[string]string, taskID string) error {
	return NewClient(Negotiated{Endpoint: endpoint}, headers).CancelTask(ctx, taskID)
}

// AwaitTerminal 轮询至终态的便捷入口（0.3）。
func AwaitTerminal(ctx context.Context, endpoint string, headers map[string]string, taskID string, interval time.Duration) (*RemoteTask, error) {
	return NewClient(Negotiated{Endpoint: endpoint}, headers).AwaitTerminal(ctx, taskID, interval)
}

// taskTerminal 终态判定（A2A 状态机：submitted/working 非终态；input-required 无交互通道按失败如实报）。
func taskTerminal(state string) (done bool, failed bool) {
	switch state {
	case "completed":
		return true, false
	case "failed", "canceled", "rejected", "input-required":
		return true, true
	}
	return false, false
}
