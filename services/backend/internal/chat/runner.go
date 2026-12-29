package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/components/retriever"
	"github.com/cloudwego/eino/schema"

	"github.com/ontoagents/ontoagents/backend/internal/inference"

	"github.com/ontoagents/ontoagents/backend/internal/runtime"
	"github.com/ontoagents/ontoagents/backend/internal/store"
	"github.com/ontoagents/ontoagents/backend/internal/tool"
)

// Service 运行服务：装配、执行、停止。
// REQ-676-ff89/M486-ff89 分域归位注：字段按「依赖注入（构造期一次装配，运行期只读）」与
// 「并发运行状态（mu 保护）」两组维护——新注入字段入上组、运行期可变表入下组。
type Service struct {
	// ---- 依赖注入组（11 项：构造期装配；assembleOverride/WrapUpModel/SummarizeModel 为单测缝）----

	// assembleOverride 单测钩子（REQ-558 暂停恢复测试直注 stub 模型；生产恒 nil 走 Assembler.Assemble）
	assembleOverride func(ctx context.Context, agent *store.Agent, conv *store.Conversation) (*BuildResult, error)
	// WrapUpModel 迭代上限收尾模型缝（REQ-628-3f9a/M436②：单测注入桩；生产恒 nil 走 buildModel 同连接）
	WrapUpModel func(ctx context.Context, agent *store.Agent) (model.BaseChatModel, error)
	// SummarizeModel 跨 run 压缩摘要模型缝（REQ-631-2cea/M439：单测注入桩；生产恒 nil 走 buildModel）
	SummarizeModel func(ctx context.Context, agent *store.Agent) (model.BaseChatModel, error)
	Store          *store.Store
	Assembler      *Assembler
	KB             KBSource            // M6：对话知识库召回（REQ-355 R1 接口反转；nil 时禁用，api 装配层适配 kb.Service）
	Runtime        runtime.Backend     // M10：沙箱执行后端（nil=inprocess；agent.RuntimeBackend=docker 时转发）
	Inference      *inference.Registry // M13：推理后端注册表（nil=仅 eino-adk；外部 CLI 后端走 runExternal）
	// Companion REQ-170 P2「KG 检索源并入」：伴生图检索源（nil=未接入）。
	// companion 包已依赖 chat，经接口反转注入避免包环（api 装配层接线）。
	Companion CompanionSource
	// Community KB-5③（M35）：全局问答社区摘要上下文源（kg.Summarizer 实现；kg 已依赖 chat，接口反转）。
	// graphrag 库本地检索全空时兜底注入社区摘要上下文（nil=未接入，行为与历史一致）。
	Community CommunitySource
	// RunObservers REQ-637-6740/M445：运行生命周期观察钩子（nil/空=零行为变化）。任务状态联动挂
	// 核心运行路径的接入点——分发在 emitAndRecord（生命周期事件唯一汇集处），见 runobserver.go。
	// 构造期一次登记、运行期只读。
	RunObservers []RunObserver

	// ---- 并发运行状态组（mu / cpAnchors 保护；进程内存态，持久状态一律落 DB——见 55 号 §1.1）----

	mu      sync.Mutex
	cancels map[string]context.CancelFunc // conversationID -> cancel
	// running REQ-521/M328 并发运行闸占位（conversationID -> true，Run/Resume 入口 acquire、
	// defer release）——cancels 注册在装配完成后，若仅凭 IsRunning 检查则「检查→注册」间有
	// 竞态窗口（双 goroutine 同会话并发 Run 可同过）；占位在同锁段内检查+置位原子化。
	running map[string]bool
	// loops REQ-385/M181：运行中 TurnLoop 句柄（conversationID -> handle）——主会话运行中
	// steer 抢占介入入口（steerRun）；TurnLoop 引擎关闭（CHAT_TURNLOOP=0）时恒空。
	loops map[string]*loopHandle
	// extApprovals REQ-206/M41 S2：外部推理后端（deepseek-harness-acp）权限转审批的挂起登记
	// （conversationID -> 决议通道；approval.request 事件发出即登记，POST ext-approval 决议）。
	// 与 in-process interruptState 挂起（跨 Run 持久化+checkpoint 恢复）不同：外部通道的权限
	// 挂起活在当前 run 进程内（SSE 保持打开），仅内存登记——进程重启即失效（dsh turn 随之终止）。
	extApprovals map[string]chan string
	// externalRetrievers REQ-456/M252：外部检索源注册表（source 名 -> eino Retriever；
	// RegisterRetrieverSource 注册，recallChainWithExternal 按名稳定序追加准入链尾部）。
	externalRetrievers map[string]retriever.Retriever
	// cpAnchors REQ-214 顺修：恢复链 checkpoint 锚点（conversationID -> 恢复时所用 checkpointID）。
	// ADK 在 Resume 后再次挂起时沿用恢复锚点 id 覆盖保存快照（adk/runner.go resumeInternal），
	// 而平台侧此前按新 runID 派生新 id 记录挂起状态——多级审批第二次恢复必报 checkpoint not exist。
	// 新 Run 清除锚点；恢复执行前从持久化挂起状态登记，进程重启也可重建恢复链。
	cpAnchors sync.Map
}

// CompanionSource 伴生图检索源接口（REQ-170 P2 / REQ-127~130 检索源矩阵扩展）。
// 实现方按会话伴生图实体标签匹配输入，返回注入文本（空=无命中）与 retrieval 事件明细；
// 引擎通信失败返回错误（chat 层降级为 run.warning，不阻断）。
type CompanionSource interface {
	RetrievalContext(ctx context.Context, conv *store.Conversation, agent *store.Agent, input string) (text string, entities []map[string]any, err error)
}

// CommunitySource 全局问答社区摘要上下文源接口（KB-5③，M35）。
// 实现方按 query 匹配社区摘要（缺失则按需生成+缓存，D5），返回注入文本与 retrieval 事件明细；
// ok=false = 无可用社区或无命中（chat 层静默跳过，行为与无社区时一致）。
type CommunitySource interface {
	CommunityContext(ctx context.Context, kbID, connID, query string) (context string, hits []map[string]any, ok bool)
}

// NewService 构造。kbSrc 为知识库检索源（REQ-355 R1 接口反转，api 装配层适配 kb.Service；nil=未接入）。
func NewService(st *store.Store, asm *Assembler, kbSrc KBSource) *Service {
	return &Service{Store: st, Assembler: asm, KB: kbSrc, cancels: map[string]context.CancelFunc{}, extApprovals: map[string]chan string{}, loops: map[string]*loopHandle{}, running: map[string]bool{}}
}

// ResolveExtApproval REQ-206/M41 S2：外部推理后端权限挂起的人工决议（approve|deny）。
// 无待决权限请求返回 ErrNoPendingExtApproval（409，前端可懂）。
func (s *Service) ResolveExtApproval(convID, decision string) error {
	s.mu.Lock()
	ch := s.extApprovals[convID]
	s.mu.Unlock()
	if ch == nil {
		return ErrNoPendingExtApproval
	}
	select {
	case ch <- decision:
		return nil
	default:
		return ErrNoPendingExtApproval
	}
}

// EmitFn 平台 SSE 事件输出函数（由 API 层注入）。
type EmitFn func(ev *Event)

// Event 平台事件（方案 §7 统一协议）。
type Event struct {
	Type  string          `json:"type"`
	RunID string          `json:"run_id,omitempty"`
	Ts    string          `json:"ts"`
	Data  json.RawMessage `json:"data,omitempty"`
}

// NewErrorEvent 构造 run.error 事件（供 API 层运行前错误直接输出）。
func NewErrorEvent(runID, code, msg string) *Event {
	return newEvent("run.error", runID, map[string]any{"code": code, "message": msg})
}

func newEvent(typ, runID string, data any) *Event {
	var raw json.RawMessage
	if data != nil {
		b, err := json.Marshal(data)
		if err == nil {
			raw = b
		}
	}
	return &Event{Type: typ, RunID: runID, Ts: time.Now().UTC().Format(time.RFC3339Nano), Data: raw}
}

// RunInput 用户输入。
type RunInput struct {
	Input        string `json:"input"`
	DebugLevel   int    `json:"debug_level"`   // REQ-117：观测级别 0 简洁 / 1 详细 / 2 调试
	DebugPersist bool   `json:"debug_persist"` // M17 阶段二：调试事件入库开关（model.step 等落 run_events）
	// ModelConnID 单路模型覆盖（REQ-174）：对话输入区模型快捷切换逐次下发；空 = 跟随智能体默认。
	// 对比模式不读取此字段（窗格级承载于 Panes[].model_conn_id）。
	ModelConnID string `json:"model_conn_id,omitempty"`
	// Panes 对比模式窗格配置（REQ-19e/19f）：≥2 时一次提问 N 路并行；nil/1 = 单路（现状）
	Panes []PaneConfig `json:"panes,omitempty"`
	// MentionAgentIDs @ 点名成员（REQ-623/M433）：结构化目标（前端 @ 菜单产物，提及序即权威序）；
	// 空=API 层文本 @ 前缀兜底解析。仅项目会话消费——mention 分散模式必带（无点名 400），
	// 其余协作模式可选（@ 直投增强，跳过协调者首轮路由）。
	MentionAgentIDs []string `json:"mention_agent_ids,omitempty"`
}

// WithModelOverride 单路模型覆盖（REQ-174）：复制 Agent 并改写模型连接（复用 REQ-144 paneAgent 机制）；
// 空覆盖原样返回。docker/外部 CLI 推理后端的模型由其自身配置决定——覆盖字段不生效（如实语义）。
func WithModelOverride(ag *store.Agent, modelConnID string) *store.Agent {
	if ag == nil || modelConnID == "" {
		return ag
	}
	return paneAgent(ag, PaneConfig{ModelConnID: modelConnID})
}

// ApplyConversationModelOverride 会话级模型覆盖（REQ-291：conversation.model_conn_id，”=跟随智能体默认）：
// 复制 Agent 并改写模型连接（与 REQ-135② 审批覆盖同构的「空=跟随」范式）。
// 合并序＝请求级（RunInput.model_conn_id，handler 层在其后应用故优先）> 会话级 > 智能体默认 > 全局默认；
// 对比窗格未选模型时（”=继承）经基座 Agent 继承会话级，窗格显式选择仍最高。
// 项目会话作用于运行目标（协调者/首成员），与 REQ-174 既有单路覆盖语义一致；
// docker/外部 CLI 推理后端由 agentd/适配器按库内 Agent 行自取模型——本覆盖不生效（沿 REQ-174 注记）。
func ApplyConversationModelOverride(conv *store.Conversation, ag *store.Agent) *store.Agent {
	if conv == nil || ag == nil || conv.ModelConnID == nil || *conv.ModelConnID == "" {
		return ag
	}
	return paneAgent(ag, PaneConfig{ModelConnID: *conv.ModelConnID})
}

// RunResult 运行结果摘要。
// ErrRunStopped 运行被停止（用户打断/抢占）的哨兵错误——后台委派链（DelegateManager.runLoop）
// 据此把委派终态归类 stopped 而非 completed（REQ-520/M327：生产 StartRun=chat.Run 对用户打断
// 返回 res.Stopped=true + nil error，桩-生产契约失配曾使打断/停止被误标 completed、
// delegate_continue 冷恢复失效、digest 半截告知成功）。
var ErrRunStopped = errors.New("chat: run stopped")

type RunResult struct {
	AssistantMessageID string `json:"assistant_message_id,omitempty"`
	Stopped            bool   `json:"stopped,omitempty"`
	Error              string `json:"error,omitempty"`
	VerifyFailed       bool   `json:"verify_failed,omitempty"` // REQ-202 ③：verify_on_stop 背压触发
}

// Run 执行一次对话运行：持久化用户消息 → 装配（M4：单 Agent / 项目多 Agent）→ 流式执行 → 翻译事件 → 持久化。
func (s *Service) Run(ctx context.Context, conv *store.Conversation, agent *store.Agent, runID string, input string, debug int, debugPersist bool, emit EmitFn) (*RunResult, error) {
	// REQ-521/M328 并发运行闸（与 A2A REQ-441④ 同构）：同会话双运行会覆盖注册 cancels（Stop
	// 只能取消最后注册者）且 TurnLoop 句柄同键覆盖（先完成者 defer 按键删除摘掉后运行者的
	// steer 句柄）。A2A.RunFunc 经此处同闸（A2A 面自身 Busy 检查在本闸之前的入端口）。
	if err := s.acquireRun(conv.ID); err != nil {
		return nil, err
	}
	defer s.releaseRun(conv.ID)
	if emit == nil {
		emit = func(*Event) {}
	}
	s.cpAnchors.Delete(conv.ID) // 新 Run 清恢复链锚点（checkpoint id 回到 runID 派生；REQ-214 顺修）

	if conv.Scope == "agent" && conv.AgentID == nil {
		return nil, errors.New("conversation is not bound to an agent")
	}

	// REQ-19e/19f 对比模式由 API 层按 RunInput.Panes 分发到 RunCompare（SSE 契约与单路一致）

	// M10 §6.3：执行后端分发——沙箱（docker/k8s Pod，形态由平台「运行环境」配置统一决定，REQ-191）→
	// Start + /run SSE 透传；inprocess → 进程内装配执行。agent.RuntimeBackend 是沙箱意图
	// （docker|k8s|auto 均视为走沙箱），实际执行形态以平台装配的 Runtime 后端为准（REQ-190：
	// auto=自动检测——分发前 Available 预检，k8s/docker 均不可达时诚实回退进程内；显式
	// 配置与实际形态不匹配发 run.warning，auto 免告警；REQ-191：动态后端 inprocess 形态
	// 即「未启用沙箱」，与静态未装配同语义回退）。
	// REQ-625/M471（专题档 02 §8.4）：代理 agent（A2A 执行后端）——整次运行=输入经 A2A 转发外部
	// Agent（直聊形态：本地零 LLM 调用、input-required 透传会话语义）；非沙箱形态，先于沙箱分发。
	if conv.Scope == "agent" && agent != nil && agent.RuntimeBackend == "a2a" {
		return s.runA2AProxy(ctx, conv, agent, runID, input, emit)
	}
	if conv.Scope == "agent" && agent != nil && agent.RuntimeBackend != "" && agent.RuntimeBackend != "inprocess" {
		if s.Runtime != nil && s.Runtime.Name() != "inprocess" {
			if p, ok := s.Runtime.(runtime.Prober); ok && !p.Available(ctx) {
				emit(newEvent("run.warning", runID, map[string]any{"message": "自动检测：k8s/docker 沙箱均不可用，本次以进程内执行"}))
			} else {
				if agent.RuntimeBackend != "auto" && agent.RuntimeBackend != s.Runtime.Name() {
					emit(newEvent("run.warning", runID, map[string]any{
						"message": fmt.Sprintf("智能体配置了 %s 执行后端，平台沙箱后端为 %s，本次以 %s 执行", agent.RuntimeBackend, s.Runtime.Name(), s.Runtime.Name()),
					}))
				}
				return s.runDocker(ctx, conv, agent, runID, input, debug, debugPersist, emit)
			}
		} else {
			emit(newEvent("run.warning", runID, map[string]any{"message": "agent 配置了沙箱执行后端但平台运行环境为进程内嵌（设置页「运行环境」可配置），已回退 inprocess"}))
		}
	}

	// M13/D-O13 §6.16：推理后端分发——外部 CLI 后端（非 eino-adk）走适配器路径（能力降级见 §6.16.4）
	if conv.Scope == "agent" && agent != nil && s.Inference != nil && s.Inference.IsExternal(agent.InferenceBackend) {
		return s.runExternal(ctx, conv, agent, runID, input, debug, emit)
	}

	// 可取消 ctx（单路注册；对比模式在 RunCompare 组级注册一处）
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

	return s.runOnce(runCtx, conv, agent, runID, input, debug, debugPersist, emit, runOpts{})
}

// runOpts 单路 inprocess 管线选项（REQ-19e/19f 对比窗格复用管线时的差异点）。
type runOpts struct {
	// HistMsgs 外部注入的历史快照（对比组级共享一次——先完成窗格的答案不进入其他窗格上下文）；
	// nil = 管线内自行加载。注入时按路复制，窗格各自追加召回 System 消息互不影响。
	HistMsgs []*schema.Message
	// SkipUserMessage 用户消息已由对比组级落库（共享提问仅存一条）
	SkipUserMessage bool
	// AssistantMeta 助手消息 meta JSON（对比窗格记录 pane 序号与单项覆盖，回放可溯源）
	AssistantMeta string
}

// runOnce 单路 inprocess 运行管线（Run 单路 / RunCompare 每窗格共用）：
// 装配 → 用户消息 → 历史组装 → run.started/技能/本体降级/召回 → 执行 → 助手消息 → 终态。
// 可取消 ctx 的注册由调用方负责（单路=Run；对比=RunCompare 组级一处，stop 整组终止）。
func (s *Service) runOnce(ctx context.Context, conv *store.Conversation, agent *store.Agent, runID string, input string, debug int, debugPersist bool, emit EmitFn, opts runOpts) (*RunResult, error) {
	// REQ-117/M17 调试模式：注入模型调用链路采集器（装饰器在模型调用期读取）
	if debug > 0 {
		rec := &debugRecorder{level: DebugLevel(debug), runID: runID, emit: emit}
		if debugPersist { // M17 阶段二：调试事件入库开关（model.step 同步落 run_events）
			rec.record = func(ev *Event) { s.emitAndRecord(ctx, conv, runID, ev, emit) }
		}
		ctx = withDebug(ctx, rec)
	}

	// REQ-224/M52：运行期事件汇——装配层/工具包装层（审批 granted·denied/hook.denied/连接器降级）
	// 经 ctx 发结构化审计事件，与常规事件同走 emitAndRecord（SSE+落库同源，schema_version=2）
	agentRef := &agentRef{} // REQ-557：tool 层事件成员归属（runConsumer 构造后接管更新）
	ctx = tool.WithEventSink(ctx, func(t string, data map[string]any) {
		if data == nil {
			data = map[string]any{}
		}
		if a := agentRef.get(); a != "" {
			if _, dup := data["agent"]; !dup {
				data["agent"] = a // approval.granted/denied、hook.denied 等成员归属（未知成员不加字段）
			}
		}
		s.emitAndRecord(context.Background(), conv, runID, newEvent(t, runID, data), emit)
	})
	// REQ-354/P2·G4：调用者身份入 ctx（ontochat 工具组落构建平面审计两列的数据源；
	// 纯附加值，装配与编排行为零变化——沿 WithEventSink 注入先例）
	if agent != nil {
		ctx = tool.WithCaller(ctx, tool.CallerInfo{
			AgentID: agent.ID, AgentName: agent.Name, ConversationID: conv.ID, Scope: conv.Scope,
		})
	}
	// REQ-668-79d0/M478-79d0：任务清单归属——本次运行入 ctx（续跑语义由调用方经
	// tool.WithTodoInherit 预设；缺省=新用户轮，上一轮清单封存）
	tri, _ := tool.TodoRunFromContext(ctx)
	tri.RunID = runID
	ctx = tool.WithTodoRun(ctx, tri)

	rt, err := s.Assembler.Assemble(ctx, agent, conv)
	if err != nil {
		return nil, err
	}

	res := &RunResult{}

	// 1) 持久化用户消息（多轮记忆来源；对比模式组级已落库，各窗格跳过）
	if !opts.SkipUserMessage {
		userMsg := &store.Message{ConversationID: conv.ID, Role: "user", Content: input}
		if _, err := s.Store.InsertMessage(userMsg); err != nil {
			return nil, fmt.Errorf("save user message: %w", err)
		}
	}

	// 2) 组装输入：历史（含刚落库的用户消息；对比窗格用组级共享快照的按路副本）
	// REQ-201/M37：tool 轮次保全 + 压缩 + 预算裁剪统一入口（context.go；full 档仅增强不裁剪）
	// REQ-393/M189：上下文预算档合并序（会话覆盖 > Agent 级 > 全局默认）——生效值随
	// run.started/context.stats 透出（与 REQ-291 模型覆盖/REQ-231 生效策略同构）
	ctxMode, ctxModeSrc := EffectiveContextMode(agent.ContextMode, conv.ContextModeOverride)
	var histMsgs []*schema.Message
	var ctxWarns []string
	var cr contextResult
	if opts.HistMsgs != nil {
		histMsgs = append([]*schema.Message(nil), opts.HistMsgs...)
		if b := ContextBudget(ctxMode); b > 0 {
			kept, desc := trimMessagesToBudget(histMsgs, b)
			histMsgs = kept
			if desc != "" {
				ctxWarns = append(ctxWarns, desc)
			}
		}
	} else {
		var err error
		cr, err = s.buildRunContext(ctx, conv, agent)
		if err != nil {
			return nil, err
		}
		histMsgs = cr.Messages
		ctxWarns = cr.Warnings
	}
	// REQ-311 A6：上下文账单——历史侧统计在注入前定格（注入侧在召回后并入）
	histCount := len(histMsgs)
	histChars := messagesChars(histMsgs)

	runCtx := ctx

	// run.started（M4：backend 标注 + 装配期告警）
	start := time.Now()
	startData := map[string]any{
		"conversation_id": conv.ID,
		"agent_name":      rt.AgentName,
		"agent_id":        agentIDOf(agent),
		"model":           rt.ModelLabel,
		"backend":         "inprocess", // M10 接入执行后端后按实际后端标注
	}
	if apMode, apSrc := effectiveApprovalPolicy(agent, conv); apMode != "" || apSrc != "agent" {
		startData["tool_approval"] = map[string]any{"mode": apMode, "source": apSrc}
	}
	// REQ-393/M189：会话级上下文预算档生效值透出（run.started——治「配了看不出」同 P-H2 语义）
	startData["context_mode"] = map[string]any{"mode": ctxMode, "source": ctxModeSrc}
	// REQ-550/M357：项目归属工程时透出创建时继承来源（写时复制行内值已固化，来源=归属工程；
	// 沿 effectiveApprovalPolicy 先例——仅归属项目的会话携带，对 audit 语义）
	if conv.Scope == "project" && conv.ProjectID != nil && *conv.ProjectID != "" {
		if p, perr := s.Store.GetProject(*conv.ProjectID); perr == nil && p.EngineeringID != "" {
			startData["engineering_defaults"] = engineeringDefaultsData(s.Store, p.EngineeringID)
		}
	}
	// REQ-582/M397：直挂路径同发 engineering_defaults（键名随 REQ-638-cf06 T3 wire 键切换——项目转发路径逐字节
	// 不变；审计面消「直挂会话创建时继承不可见」缺口，与 REQ-584 Trace chip 前端消费配对）
	if engID := conv.EngineeringID; engID != nil && *engID != "" {
		startData["engineering_defaults"] = engineeringDefaultsData(s.Store, *engID)
	}
	// REQ-291：运行配置审计——当轮生效的推理参数恒落（未设置不臆造数值，缺省=跟随后端协议默认，
	// anthropic 通道温度钳 [0,1] 与 max_tokens 兜底见 modelbuild；协议级整形不在本键还原范围）
	if agent.Temperature != nil {
		startData["temperature"] = *agent.Temperature
	}
	if agent.MaxTokens != nil {
		startData["max_tokens"] = *agent.MaxTokens
	}
	// REQ-311 A4：迭代上限生效值（≤0 归一 25 的规则此前只发生在 ADK 内部，「配了 0 实际跑 25」不可感知）
	if rt.MaxIteration > 0 {
		startData["max_iteration_effective"] = rt.MaxIteration
	}
	if len(rt.Warnings) > 0 {
		startData["warnings"] = rt.Warnings
	}
	if len(rt.TaskUpstream) > 0 { // REQ-655-8c1b：子任务本次运行收到的上游交付（过程留痕）
		startData["task_upstream"] = rt.TaskUpstream
	}
	// REQ-117 装配快照（REQ-311 A2 口径变更：debug≥1 恒含 instruction 全文与分段——instruction
	// 为用户自配内容非第三方注入，剥离原本防的是召回文本泄漏，该顾虑由调试档 model.step 承载不变）
	if debug >= 1 && rt.Snapshot != nil {
		startData["assembly"] = rt.Snapshot
	}
	s.emitAndRecord(runCtx, conv, runID, newEvent("run.started", runID, startData), emit)

	// REQ-201/M37：上下文工程诚实标注（压缩/裁剪不静默）；REQ-311 A6：末条压缩/裁剪警告附结构化字段
	for i, w := range ctxWarns {
		data := map[string]any{"message": w}
		if cr.Compression != nil && i == len(ctxWarns)-1 {
			data["compression"] = map[string]any{
				"kind": cr.Compression.Kind, "before_tokens": cr.Compression.BeforeTokens,
				"after_tokens": cr.Compression.AfterTokens, "dropped": cr.Compression.Dropped,
				"compactor": cr.Compression.Compactor, // REQ-396：压缩执行方透出
			}
		}
		s.emitAndRecord(runCtx, conv, runID, newEvent("run.warning", runID, data), emit)
	}

	// skill.loaded（§6.12：本次运行实际生效的技能，M9 挂载生效）
	if len(rt.LoadedSkills) > 0 {
		skills := make([]map[string]string, 0, len(rt.LoadedSkills))
		for _, sk := range rt.LoadedSkills {
			skills = append(skills, map[string]string{"id": sk.ID, "name": sk.Name})
		}
		s.emitAndRecord(runCtx, conv, runID, newEvent("skill.loaded", runID, map[string]any{"skills": skills}), emit)
	}

	// 本体降级（M8 §6.10-4：挂载运行方案但 facade 不可达/方案停止 → 单次失败即降级，
	// ontology.unavailable 事件，不重试风暴，普通对话/知识库不受影响，恢复后下一条消息自动恢复）
	if rt.OntoUnavailable != nil {
		s.emitAndRecord(runCtx, conv, runID, newEvent("ontology.unavailable", runID, map[string]any{
			"profile_id": rt.OntoUnavailable.ProfileID,
			"reason":     rt.OntoUnavailable.Reason,
		}), emit)
	}

	// 知识库召回（M6，§11/§6.9：提问先检索 → retrieval 事件 → 上下文注入；失败降级不阻断）
	// REQ-201 A4：上下文准入 Provider 链（recallChain，未来第三方来源注册于此）
	// REQ-311 A6：逐源记录注入量（messages/chars），召回完成发 context.stats 上下文账单事件
	//（发在 run.started 之后——召回依赖历史装配产物，事件随其物理时序；账单单一事件承载完整数据）
	injections := make([]map[string]any, 0, 2)
	// REQ-456：链名清单与链同源派生（内置 kb/companion + 外部注册源按名序）——
	// context.stats 逐源注入量与实际消费链不再依赖两份手写清单对齐
	chain := s.recallChainWithExternal()
	recallNames := append([]string{"kb", "companion", "memory"}, externalSourceNames(s)...)
	for i, rp := range chain {
		before := len(histMsgs)
		histMsgs = rp(runCtx, conv, agent, runID, input, histMsgs, emit)
		if n := len(histMsgs) - before; n > 0 {
			src := "recall"
			if i < len(recallNames) {
				src = recallNames[i]
			}
			injections = append(injections, map[string]any{
				"source": src, "messages": n, "chars": messagesChars(histMsgs[len(histMsgs)-n:]),
			})
			// REQ-516/M323（P03）：召回注入即落库（system 角色）——注入此前仅存活于内存 histMsgs，
			// steer 抢占轮 GenInput 经 buildRunContext 全量重建（ListMessages+ListToolEvents）时
			// 本轮检索上下文不在任何持久化载体而静默丢失；落库后续轮历史可见（mergeToolTurns
			// 对 system 原样保留）。失败仅告警不阻断（与召回降级同口径）。
			s.persistRecallInjections(runCtx, conv, runID, src, histMsgs[len(histMsgs)-n:], emit)
		}
	}
	// REQ-631-2cea/M439①：预算随模型窗口（standard=声明/预设/128k 公式；compact/full 沿存量）
	budgetTokens, ctxWindow, ctxWindowSrc, ctxMaxOut := s.effectiveBudget(ctxMode, agent)
	// REQ-531/M338（P12）：注入预算复检——历史裁剪在 buildRunContext（注入前），召回注入发生在
	// 裁剪之后不受 context_mode 约束（compact 档 6k 配 graphrag+community+伴生可叠加数 k tokens
	// 无治理）。复检：历史+注入总 tokens 超预算 → 按注入条目**尾部优先**（最早注入先删——保留
	// 最相关末源）逐源截断整条 system 注入并 run.warning 诚实标注（沿 A2 截断标注纪律）。
	// 已落库的 system 消息（REQ-516）不回收（续轮可见性优先——截断仅作用本轮装配内存态）。
	totalTokens := estimateMessages(histMsgs)
	trimRatio := 0.0
	if totalTokens > budgetTokens && len(injections) > 0 {
		trimRatio = 1.0 - float64(budgetTokens)/float64(totalTokens)
		for i := 0; i < len(injections) && totalTokens > budgetTokens; i++ {
			inj := injections[i]
			n, _ := inj["messages"].(int)
			if n <= 0 {
				continue
			}
			start := histCount // 注入区起点（历史区之后）
			if start+n > len(histMsgs) {
				continue
			}
			removed := histMsgs[start : start+n]
			removedTokens := estimateMessages(removed)
			histMsgs = append(histMsgs[:start], histMsgs[start+n:]...)
			totalTokens -= removedTokens
			inj["trimmed"] = true
			inj["trimmed_messages"] = n
			s.emitAndRecord(runCtx, conv, runID, newEvent("run.warning", runID, map[string]any{
				// REQ-576/M391：源名人话映射（消「召回注入"memory"」英文裸词——与前端 injectSourceLabel 同口径）
				"message": fmt.Sprintf("上下文超预算（%s 档 %d tokens）——召回注入「%s」%d 条已截断（本轮不参与装配，落库副本续轮仍可见）", contextModeLabel(ctxMode), budgetTokens, injectSourceLabelCN(fmt.Sprintf("%v", inj["source"])), n),
			}), emit)
		}
	}
	injectionTokens := 0
	for _, inj := range injections {
		if t, ok := inj["chars"].(int); ok {
			injectionTokens += t
		}
	}
	stats := map[string]any{
		"budget_mode":        contextModeLabel(ctxMode),
		"budget_mode_source": ctxModeSrc,
		"budget_tokens":      budgetTokens,
		// REQ-631-2cea/M439①：窗口与公式各项透出（declared/preset/fallback）
		"context_window":      ctxWindow,
		"context_window_src":  ctxWindowSrc,
		"max_output_reserved": ctxMaxOut,
		"history_messages":    histCount,
		"history_chars":       histChars,
		"history_tokens":      estimateMessages(histMsgs[:min(histCount, len(histMsgs))]),
		"pruned_count":        cr.PrunedCount,
		"summarized":          cr.Summarized,
		"injections":          injections,
		// REQ-531/M338：注入占比（per-section 归因最小兑现——54 号开放问题 2）
		"injection_ratio": func() float64 {
			if budgetTokens > 0 {
				return float64(injectionTokens) / float64(budgetTokens)
			}
			return 0
		}(),
		"trim_ratio": trimRatio,
	}
	s.emitAndRecord(runCtx, conv, runID, newEvent("context.stats", runID, stats), emit)

	// 中断恢复（M11 收尾）：新消息运行会放弃既有挂起中断（checkpoint 清理 + 状态清除）
	if conv.InterruptState != "" {
		s.abandonInterrupt(runCtx, conv, runID, emit)
	}

	rc := newRunConsumer(s, runCtx, conv, runID, rt, emit, start, debugPersist, agentRef)
	rc.assistantMeta = opts.AssistantMeta
	// REQ-453/M249：callbacks 统一执行观测面（model/tool 计时/错误/token 落 obs.timing，
	// level>0 才激活——与 model.step 同门控；debugModel 维持现状评估结论见 callbacks.go 注）
	obs := &obsHandler{level: DebugLevel(debug)}
	// REQ-385/M181：TurnLoop push-based 引擎（默认开；CHAT_TURNLOOP=0 回滚）——长任务有界增量
	// （轮间 checkpoint+每轮产物即刷即持久化）与运行中 steer 抢占（SteerRun→Push(WithPreempt)）；
	// 工作流 Runner 与外部 CLI 路径不在此分支（编排自有循环语义/独立适配器）。
	if turnLoopEnabled() && rt.Workflow == nil {
		s.runTurnLoop(runCtx, rc, conv, agent, rt, runID, checkPointIDOf(runID), histMsgs, nil, obs, opts.HistMsgs == nil)
	} else {
		// WithCheckPointID（M11 收尾）：中断时 ADK 自动存 checkpoint，供 Resume 定向恢复
		rc.consume(rt.Runner.Run(runCtx, histMsgs, adk.WithCheckPointID(checkPointIDOf(runID)), adk.WithCallbacks(obs)))
	}
	rc.subagentLeave(rc.lastAgent)

	// 4)+5) run 收尾单源（REQ-390①/M186：assistant 落库+finishData+终态事件+verify 背压+
	// 不变量检查——runOnce/Resume 两处 ~126 行近重复与漂移消除；行为口径见 runFinalize 注）
	return s.runFinalize(runCtx, rc, conv, agent, runID, start, emit, res, finalizeOpts{
		AssistantMeta:  opts.AssistantMeta,
		VerifyOnStop:   true, // runOnce 语义：verify_on_stop 背压生效（失败不标记 completed）
		InvariantCheck: true, // REQ-210：completed 收尾不变量检查
	}), nil
}

// finalizeOpts run 收尾分叉参数（REQ-390①：单源化时如实保留两路既有行为差异——
// Resume 收尾历史上不跑 verify 背压与不变量检查〔对齐口径随 REQ-388 C4 轮评估〕）。
type finalizeOpts struct {
	AssistantMeta  string // 对比窗格 meta
	VerifyOnStop   bool
	InvariantCheck bool
}

// runFinalize run 收尾单源函数（REQ-390①/M186）：assistant 消息落库 → 终态事件四分支
// （stopped/run.error/interrupted/default completed）→ verify_on_stop 背压（VerifyOnStop）→
// 不变量检查（InvariantCheck）。runOnce 与 Resume 共用；finishData 含耗时/usage/finish_reason。
func (s *Service) runFinalize(ctx context.Context, rc *runConsumer, conv *store.Conversation, agent *store.Agent, runID string, start time.Time, emit EmitFn, res *RunResult, opts finalizeOpts) *RunResult {
	// REQ-406①/M202：收尾刷尾段——message.segment 完整分解本轮正文（回放以段重建交错流，
	// 与 assistant 消息全文互补；分段事件先落，确保 ts 序在终态事件前）
	s.flushTextSegment(rc, conv, runID, emit)
	if len(rc.buf) > 0 {
		asg := &store.Message{ConversationID: conv.ID, Role: "assistant", Content: string(rc.buf), Meta: opts.AssistantMeta}
		if m, err := s.Store.InsertMessage(asg); err == nil {
			res.AssistantMessageID = m.ID
		} else {
			log.Printf("[chat] save assistant message: %v", err)
		}
	} else if res.AssistantMessageID == "" {
		// TurnLoop 轮界已把本轮助手产物落库（flushTurnAssistant 清空 buf）——最终消息取那一条
		res.AssistantMessageID = rc.lastTurnAssistantID
	}
	finishData := func(reason string) map[string]any {
		data := map[string]any{"reason": reason, "elapsed_ms": time.Since(start).Milliseconds()}
		if rc.lastUsage != nil {
			data["usage"] = map[string]any{
				"prompt_tokens":     rc.lastUsage.PromptTokens,
				"completion_tokens": rc.lastUsage.CompletionTokens,
				"total_tokens":      rc.lastUsage.TotalTokens,
			}
			// REQ-397/M193：per-tool 成本归因（差值口径；末步未决调用无「结果回喂」差值不归属——
			// 诚实边界：并行调用均摊、unknown=聚合时名字不可得）
			if len(rc.toolUsageAgg) > 0 {
				type toolTok struct {
					Tool        string `json:"tool"`
					TotalTokens int    `json:"total_tokens"`
				}
				arr := make([]toolTok, 0, len(rc.toolUsageAgg))
				for t, n := range rc.toolUsageAgg {
					arr = append(arr, toolTok{Tool: t, TotalTokens: n})
				}
				sort.Slice(arr, func(i, j int) bool { return arr[i].TotalTokens > arr[j].TotalTokens })
				data["usage_by_tool"] = arr
			}
			// REQ-557/M364 过程账本：成员维度 token 归因（默认开启不经 debug 门控——与 model.step
			// 的关键差别；近似口径沿 REQ-397：并行均摊/余数归首个，闭合偏差仅并行均摊余数）
			if len(rc.agentUsageAgg) > 0 {
				type agentTok struct {
					Agent       string `json:"agent"`
					TotalTokens int    `json:"total_tokens"`
				}
				arr := make([]agentTok, 0, len(rc.agentUsageAgg))
				for a, n := range rc.agentUsageAgg {
					arr = append(arr, agentTok{Agent: a, TotalTokens: n})
				}
				sort.Slice(arr, func(i, j int) bool { return arr[i].TotalTokens > arr[j].TotalTokens })
				data["usage_by_agent"] = arr
			}
		}
		if rc.lastFinish != "" {
			data["finish_reason"] = rc.lastFinish
		}
		return data
	}
	switch {
	case rc.stopped:
		s.emitAndRecord(ctx, conv, runID, newEvent("run.finished", runID, finishData("stopped")), emit)
		res.Stopped = true
	case rc.runErr != "":
		errData := map[string]any{"code": "run_failed", "message": rc.runErr, "elapsed_ms": time.Since(start).Milliseconds()}
		if rc.lastFinish != "" { // 截断类失败的关键证据（max_tokens/length），排障可见
			errData["finish_reason"] = rc.lastFinish
		}
		s.emitAndRecord(ctx, conv, runID, newEvent("run.error", runID, errData), emit)
		res.Error = rc.runErr
	case rc.interrupted:
		// M11 收尾：挂起等待答复（区别于 completed / stopped）
		s.emitAndRecord(ctx, conv, runID, newEvent("run.finished", runID, finishData("interrupted")), emit)
	case rc.paused:
		// REQ-558/M365：pause 安全点挂起（对称 interrupted；pause_state 已由 OnAgentEvents 落库）
		s.emitAndRecord(ctx, conv, runID, newEvent("run.finished", runID, finishData("paused")), emit)
	case rc.maxIterHit:
		// REQ-628-3f9a/M436②：迭代上限优雅收尾——一次无工具收尾调用给出阶段结论
		//（部分产物已由函数头部 rc.buf 落库；收尾文本独立成 assistant 消息可溯源）。
		// 边界：该路径不走 verify_on_stop/不变量检查（degraded completion 非 completed 语义）；
		// 收尾失败回落 run.error 原语义（不吞错）。
		if !s.wrapUpAfterMaxIter(ctx, rc, conv, agent, runID, emit, finishData) {
			limit := 0
			if rc.rt != nil {
				limit = rc.rt.MaxIteration
			}
			msg := fmt.Sprintf("已达最大迭代次数上限（%d），且收尾调用失败", limit)
			s.emitAndRecord(ctx, conv, runID, newEvent("run.error", runID, map[string]any{
				"code": "run_failed", "message": msg, "elapsed_ms": time.Since(start).Milliseconds(),
			}), emit)
			res.Error = msg
		}
	default:
		// REQ-202 ③ verify_on_stop 背压：验证命令失败不标记 completed（verify_failed + 事件透出输出）
		if agent != nil && agent.VerifyCommand != "" {
			dir := ""
			if a := s.Assembler; a != nil {
				pid := ""
				if conv.ProjectID != nil {
					pid = *conv.ProjectID
				}
				// REQ-637-6740：任务会话在任务工作目录内验证（与装配期文件工具安全根同源）。
				dir = a.resolveWorkRoot(assembleScope{ProjectID: pid, TaskWorkDir: a.TaskWorkDirOf(conv)}, agent)
			}
			if out, verr := RunVerification(ctx, agent.VerifyCommand, dir); verr != nil {
				// REQ-224/M52（51 号 W1）：verify 升独立事件（失败；run.warning/run.finished reason 兼容保留）
				s.emitAndRecord(ctx, conv, runID, newEvent("verify.failed", runID, map[string]any{
					"command": agent.VerifyCommand, "output": truncateRunes(out, 1500), "error": verr.Error(),
				}), emit)
				// REQ-553 事件点规则（107 号 §4.3②）：verify_failed 命中冲突规则档 event 条目 →
				// 运行收束后无活运行可挂起，落 pending 裁决单+conflict.detected（裁决后回注消息新运行）。
				// 默认档无 event 条目=零行为变化；规则档关闭/解析失败同样零命中。
				s.detectEventConflict(ctx, conv, runID, "verify.failed",
					"verify_on_stop 验证未通过——按规则档转人工裁决（pending）：命令 "+agent.VerifyCommand+" 失败 "+verr.Error(), emit)
				s.emitAndRecord(ctx, conv, runID, newEvent("run.warning", runID, map[string]any{
					"message": "verify_on_stop 验证未通过，本次运行不标记完成: " + verr.Error(),
					"output":  truncateRunes(out, 1500),
				}), emit)
				fin := finishData("verify_failed")
				s.emitAndRecord(ctx, conv, runID, newEvent("run.finished", runID, fin), emit)
				res.VerifyFailed = true
				res.Error = "verify_failed: " + verr.Error()
				return res
			}
		}
		if agent != nil && agent.VerifyCommand != "" {
			// REQ-224/M52（51 号 W1）：verify 升独立事件（通过）
			s.emitAndRecord(ctx, conv, runID, newEvent("verify.completed", runID, map[string]any{
				"command": agent.VerifyCommand,
			}), emit)
		}
		s.emitAndRecord(ctx, conv, runID, newEvent("run.finished", runID, finishData("completed")), emit)
		// REQ-210/M37 随轮兑现：运行时不变量检查（01 §9 搭车件）——completed 收尾时工具调用/结果计数
		// 必须配对（"模型可见即已记录"），不一致以 run.warning 诚实透出（dangling 调用已被历史重建
		// 补「结果未知」合成文本，context.go mergeToolTurns；中断/停止收尾的悬空调用属预期不告警）。
		if opts.InvariantCheck && rc.toolCalls != rc.toolResults {
			s.emitAndRecord(ctx, conv, runID, newEvent("run.warning", runID, map[string]any{
				"message":    fmt.Sprintf("运行时不变量检查：工具调用/结果计数不一致（%d call / %d result），悬空调用已在历史重建中补「结果未知」文本", rc.toolCalls, rc.toolResults),
				"tool_calls": rc.toolCalls, "tool_results": rc.toolResults,
			}), emit)
		}
	}
	return res
}

// paneMetaJSON 窗格助手消息 meta（有效配置快照：pane 序号 + run_id + Agent 引用 + 单项覆盖 + 历史口径）。
func agentIDOf(ag *store.Agent) string {
	if ag == nil {
		return ""
	}
	return ag.ID
}

// checkPointIDOf 运行 → 中断检查点 ID（Run 传入 WithCheckPointID 与中断落库共用）。
func checkPointIDOf(runID string) string { return "ckpt_" + runID }

// interruptState 会话中断挂起信息（conversation.interrupt_state JSON）。
// TargetID 为中断点地址串（InterruptCtx.ID），恢复时作为 ResumeParams.Targets 的键定向投递答复。
// Kind：ask_human（自由答复）/ approval（工具审批，恢复数据 approve|deny）。
type interruptState struct {
	Kind         string   `json:"kind"`
	CheckpointID string   `json:"checkpoint_id"`
	TargetID     string   `json:"target_id"`
	Question     string   `json:"question"`
	Choices      []string `json:"choices,omitempty"`
	ToolName     string   `json:"tool_name,omitempty"`
	Arguments    string   `json:"arguments,omitempty"`
	RunID        string   `json:"run_id"`
	// Node REQ-205③：工作流挂起节点（HITL 闸门节点化——会话级单槽载体上的节点标注；
	// 空=非工作流或未知节点。恢复仍沿 CheckpointID/TargetID 定向，本字段为进度呈现与回放定位）
	Node string `json:"node,omitempty"`
	// ConflictID REQ-553/M360：分歧裁决单指针（kind='conflict' 时必填——conflict_review 表审计行 id，
	// resolve 端点据此定位裁决单并复用 Service.Resume 定向恢复）
	ConflictID string `json:"conflict_id,omitempty"`
}

// handleInterrupted 捕获运行中断（ask_human / 工具审批）：提取根因中断点信息，
// 挂起状态落 conversation.interrupt_state，发 run.interrupted 事件（前端渲染答复/审批卡）。
// checkpoint id 取恢复链锚点（REQ-214 顺修：Resume 后再次挂起时 ADK 沿用锚点 id 保存快照），
// 无锚点（新 Run）按 runID 派生。
// effectiveApprovalPolicy REQ-231④ 生效策略透出：当前 run 实际生效的审批档与覆盖来源
// （与装配期合并同语义；run 头显示用，治 P-H2 生效策略不可见）。
// 合并语义：会话级 off→关闭（source=conversation）；会话级 on→保留 agent 档、空档升 all
// （source=conversation）；会话级空→跟随 agent（source=agent）。档位值域 ”|all|danger（REQ-231①）。
func effectiveApprovalPolicy(agent *store.Agent, conv *store.Conversation) (mode, source string) {
	mode = agent.ToolApproval
	source = "agent"
	var convAp string
	if conv.ToolApproval != nil {
		convAp = *conv.ToolApproval // ''=跟随智能体 | on | off（迁移 016）
	}
	switch convAp {
	case "off":
		return "", "conversation"
	case "on":
		if mode == "" {
			mode = "all"
		}
		return mode, "conversation"
	}
	return mode, source
}

func (s *Service) handleInterrupted(ctx context.Context, conv *store.Conversation, runID string, ii *adk.InterruptInfo, emit EmitFn, nodeName string) {
	cpID := checkPointIDOf(runID)
	if anchor, ok := s.cpAnchors.Load(conv.ID); ok {
		if a, ok2 := anchor.(string); ok2 && a != "" {
			cpID = a
		}
	}
	st := interruptState{CheckpointID: cpID, RunID: runID, Node: nodeName}
	if ii != nil {
		var chosen *adk.InterruptCtx
		for _, c := range ii.InterruptContexts {
			if c == nil {
				continue
			}
			if chosen == nil || (c.IsRootCause && !chosen.IsRootCause) {
				chosen = c
			}
			if c.IsRootCause {
				break
			}
		}
		if chosen != nil {
			st.TargetID = chosen.ID
			if b, err := json.Marshal(chosen.Info); err == nil {
				var hi struct {
					Question   string   `json:"question"`
					Choices    []string `json:"choices"`
					ToolName   string   `json:"tool_name"`
					Arguments  string   `json:"arguments"`
					ConflictID string   `json:"conflict_id"`
				}
				if json.Unmarshal(b, &hi) == nil {
					switch {
					case hi.ConflictID != "":
						// REQ-553：分歧裁决挂起（submit_review 命中规则档）——kind=conflict 外显裁决卡
						st.Kind, st.Question, st.Choices = "conflict", hi.Question, hi.Choices
						st.ConflictID = hi.ConflictID
					case hi.Question != "":
						st.Kind, st.Question, st.Choices = "ask_human", hi.Question, hi.Choices
					case hi.ToolName != "":
						st.Kind, st.ToolName, st.Arguments = "approval", hi.ToolName, hi.Arguments
					}
				}
			}
		}
	}
	if st.Kind == "" {
		st.Kind = "ask_human" // 未知中断信息形态的兜底（答复卡至少可展示并定向续跑）
	}
	if b, err := json.Marshal(st); err == nil {
		_ = s.Store.SetConversationInterruptState(conv.ID, string(b), "interrupt:"+runID)
		s.emitAndRecord(ctx, conv, runID, newEvent("state.changed", runID, map[string]any{
			"field": "interrupt_state", "reason": "interrupt", "kind": st.Kind,
		}), emit)
	}
	data := map[string]any{
		"kind": st.Kind, "checkpoint_id": st.CheckpointID, "target_id": st.TargetID,
		"question": st.Question, "choices": st.Choices,
		"tool_name": st.ToolName, "arguments": st.Arguments,
		"node":        st.Node,       // REQ-205③：工作流挂起节点（节点级 HITL 定位）
		"conflict_id": st.ConflictID, // REQ-553：分歧裁决单指针（裁决卡 resolve 动作数据源）
	}
	s.emitAndRecord(ctx, conv, runID, newEvent("run.interrupted", runID, data), emit)
}

// abandonInterrupt 新消息运行时放弃挂起中断（清 checkpoint + 挂起状态，发警告事件）。
func (s *Service) abandonInterrupt(ctx context.Context, conv *store.Conversation, runID string, emit EmitFn) {
	var st interruptState
	if json.Unmarshal([]byte(conv.InterruptState), &st) == nil && st.CheckpointID != "" && s.Assembler.CheckPoints != nil {
		_ = s.Assembler.CheckPoints.Delete(ctx, st.CheckpointID)
	}
	_ = s.Store.SetConversationInterruptState(conv.ID, "", "abandon:"+runID)
	s.emitAndRecord(ctx, conv, runID, newEvent("state.changed", runID, map[string]any{
		"field": "interrupt_state", "reason": "abandon",
	}), emit)
	s.emitAndRecord(ctx, conv, runID, newEvent("run.warning", runID, map[string]any{
		"message": "已有挂起的提问未答复，本次新消息按新问题运行（原提问已放弃）",
	}), emit)
}

// agentRef 当前成员可变引用（REQ-557/M364 过程账本）——trackAgent 切换时更新、sink 闭包读之；
// tool 层事件（approval.granted/denied、hook.denied 经 WithEventSink 发出）归属注入的数据通道。
type agentRef struct {
	mu   sync.Mutex
	name string
}

func (a *agentRef) set(name string) {
	a.mu.Lock()
	a.name = name
	a.mu.Unlock()
}

func (a *agentRef) get() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.name
}

// runConsumer 单次运行的事件消费状态（Run 与 Resume 共用同一事件翻译管线）。
type runConsumer struct {
	s     *Service
	ctx   context.Context
	conv  *store.Conversation
	runID string
	rt    *BuildResult
	emit  EmitFn
	start time.Time

	rootAgent     string
	subagentLeave func(string)
	trackAgent    func(string)
	emitReasoning func(string)
	recordDelta   func(string)
	persistDeltas bool // REQ-224⑤：message.delta 随 debug_persist 门控落库

	buf []byte
	// segmentMark REQ-406①/M202：正文分段落点（buf 偏移）——工具调用边界/收尾时此前增量
	// 作为 message.segment 事件持久化（按段非按 token，有界存储），回放据此重建交错正文
	segmentMark int
	segSeq      int
	stopped     bool
	// REQ-210：工具调用/结果计数（completed 收尾不变量检查用）
	toolCalls     int
	toolResults   int
	runErr        string
	interrupted   bool
	lastUsage     *schema.TokenUsage
	lastFinish    string
	toolAgg       map[int]*pendingToolCall
	toolCallAt    map[string]time.Time      // REQ-117：tool.call 发出时刻 → tool.result 计算执行耗时
	toolCallArg   map[string]string         // REQ-224 H10：tool_call_id → 入参 JSON 原文（facade 命中抽取用）
	toolCallUsage map[string]*usageSnapshot // REQ-397/M193：tool_call_id → 发起步 usage 快照（差值归因）
	toolUsageAgg  map[string]int            // REQ-397：工具名 → 归因 total_tokens 聚合
	agentUsageAgg map[string]int            // REQ-557/M364：成员名 → 归因 total_tokens 聚合（过程账本——run.finished usage_by_agent 默认开启）
	curAgent      *agentRef                 // REQ-557：当前成员可变引用（tool 层事件 approval.*/hook.denied 归属注入——WithEventSink ctx 键同款模式）
	lastAgent     string
	paused        bool // REQ-558/M365：pause 安全点挂起（终态 run.finished reason=paused）
	maxIterHit    bool // REQ-628-3f9a/M436②：迭代上限优雅收尾标记（runFinalize 发一次无工具收尾调用；终态 reason=max_iterations）

	// lastTurnAssistantID TurnLoop 轮界落库的最后一条助手消息 id（flushTurnAssistant 置位——轮循环自己落库
	// 后 buf 清空，收尾无法再落一次）；runFinalize 以它回填 res.AssistantMessageID——A2A 执行器／后台委派／
	// 引用归因按这个 id 回读最终消息。assistantMeta 对比窗格 meta，轮界落库同样带上。
	lastTurnAssistantID string
	assistantMeta       string
}

// newRunConsumer 构造事件消费者（Run 与 Resume 共用；闭包绑定自身状态）。
func newRunConsumer(s *Service, ctx context.Context, conv *store.Conversation, runID string, rt *BuildResult, emit EmitFn, start time.Time, persistDeltas bool, curAgent *agentRef) *runConsumer {
	rc := &runConsumer{
		s: s, ctx: ctx, conv: conv, runID: runID, rt: rt, emit: emit, start: start,
		persistDeltas: persistDeltas,
		rootAgent:     rt.AgentName,
		toolAgg:       map[int]*pendingToolCall{},
		toolCallAt:    map[string]time.Time{},
		toolCallArg:   map[string]string{},
		toolCallUsage: map[string]*usageSnapshot{},
		toolUsageAgg:  map[string]int{},
		agentUsageAgg: map[string]int{},
	}
	// REQ-557：当前成员引用（trackAgent 切换时更新；runOnce/Resume 的 sink 闭包读之——
	// 事件消费与流式回调大体同 goroutine，互斥锁兜底并行安全；nil=自建〔单测/无 sink 场景〕）
	if curAgent == nil {
		curAgent = &agentRef{}
	}
	rc.curAgent = curAgent
	curAgent.set(rt.AgentName) // root 成员即当前（委派进入成员时 trackAgent 覆写）
	rc.subagentLeave = func(name string) {
		if name != "" && name != rc.rootAgent {
			s.emitAndRecord(rc.ctx, conv, runID, newEvent("subagent.exit", runID, map[string]any{"agent": name}), emit)
		}
		// REQ-205/M40：工作流节点完成事件（节点级进度持久化——回放/进度高亮/中断节点定位）
		if rt.Workflow != nil {
			s.emitAndRecord(rc.ctx, conv, runID, newEvent("workflow.node", runID, map[string]any{
				"mode": rt.Workflow.Mode, "node": name, "phase": "completed",
				"index": workflowNodeIndex(rt.Workflow, name), "total": len(rt.Workflow.Nodes),
			}), emit)
		}
	}
	rc.trackAgent = func(name string) {
		if name == "" || name == rc.lastAgent {
			return
		}
		if rc.lastAgent != "" {
			rc.subagentLeave(rc.lastAgent)
		}
		if name != rc.rootAgent {
			s.emitAndRecord(rc.ctx, conv, runID, newEvent("subagent.enter", runID, map[string]any{"agent": name}), emit)
		}
		// REQ-205/M40：工作流节点开始事件
		if rt.Workflow != nil && name != "" {
			s.emitAndRecord(rc.ctx, conv, runID, newEvent("workflow.node", runID, map[string]any{
				"mode": rt.Workflow.Mode, "node": name, "phase": "started",
				"index": workflowNodeIndex(rt.Workflow, name), "total": len(rt.Workflow.Nodes),
			}), emit)
		}
		rc.lastAgent = name
		curAgent.set(name)
	}
	rc.emitReasoning = func(delta string) {
		if delta != "" {
			s.emitAndRecord(rc.ctx, conv, runID, newEvent("reasoning.delta", runID, map[string]any{"delta": delta}), emit)
		}
	}
	rc.recordDelta = func(delta string) {
		rc.buf = append(rc.buf, delta...)
		if len(delta) > 0 {
			// REQ-224/M52⑤：message.delta 落库评估定案=随 debug_persist 门控（同 model.step）——
			// 开启调试入库的会话回放缺口闭合；默认不落库（体积/写放大权衡，正文消息流可见）
			if rc.persistDeltas {
				s.emitAndRecord(rc.ctx, conv, runID, newEvent("message.delta", runID, map[string]any{"delta": delta}), emit)
			} else {
				emit(newEvent("message.delta", runID, map[string]any{"delta": delta}))
			}
		}
	}
	return rc
}

// humanizeRunErr 把两类工具链底层失败翻译为可读信息，其余错误原样返回。
// 背景（2026-09-27 复杂问题答到一半即止排查）：Anthropic 协议下思考、回复与流式工具调用参数
// 共享 max_tokens 输出预算，低预算下工具参数 JSON 未写完即断流，eino ToolsNode 解析报
// "failed to unmarshal arguments ... eof"——用户观感是「回答到一半卡住」。两类信号分口径：
//   - finish_reason=max_tokens/length（Anthropic stop_reason 原样透传）→ 输出预算截断，给调参指引；
//   - 仅参数解析失败（finish_reason 正常收尾）→ 参数为空/非法（空参数已由 toolargs.go 归一化兜底，
//     剩余为畸形 JSON），如实描述不再臆断截断。
//     原始错误始终附在末尾便于排障。
func humanizeRunErr(msg, finishReason string) string {
	if msg == "" {
		return msg
	}
	argsBroken := strings.Contains(msg, "failed to unmarshal arguments")
	truncated := finishReason == "max_tokens" || finishReason == "length"
	switch {
	case truncated:
		return "输出在达到 max_tokens 上限时被截断（深度思考、回复与工具调用参数共享该预算），本次运行中止；可在智能体配置调大「最大回复 tokens」后重试。原始错误：" + msg
	case argsBroken:
		return "工具调用参数解析失败（参数 JSON 为空或非法），本次运行中止；可重试或换一种问法。原始错误：" + msg
	}
	return msg
}

// consume 消费 ADK 事件流并翻译为平台事件（方案 §7）；中断事件在此捕获。
func (rc *runConsumer) consume(iter *adk.AsyncIterator[*adk.AgentEvent]) {
	s, runCtx, conv, runID, rt, emit := rc.s, rc.ctx, rc.conv, rc.runID, rc.rt, rc.emit
	for {
		ev, ok := iter.Next()
		if !ok {
			break
		}
		if ev.Err != nil {
			// 取消类（用户 Stop 的 ctx 取消 / TurnLoop 抢占与优雅停止的 *adk.CancelError，
			// REQ-385/M181）→ stopped 语义；抢占续跑时由 OnAgentEvents 复位（运行未终）。
			var ce *adk.CancelError
			if errors.Is(ev.Err, context.Canceled) || errors.As(ev.Err, &ce) {
				rc.stopped = true
			} else if errors.Is(ev.Err, adk.ErrExceedMaxIterations) {
				// REQ-628-3f9a/M436②：迭代上限→优雅收尾标记（runFinalize 发无工具收尾调用）
				rc.maxIterHit = true
			} else {
				rc.runErr = humanizeRunErr(ev.Err.Error(), rc.lastFinish)
			}
			break
		}
		rc.trackAgent(ev.AgentName)
		// 中断恢复（M11 收尾）：挂起运行等待用户答复（Output 通常为空，须在 Output 判空前处理）
		if ev.Action != nil && ev.Action.Interrupted != nil {
			rc.interrupted = true
			s.handleInterrupted(runCtx, conv, runID, ev.Action.Interrupted, emit, rc.lastAgent)
			continue
		}
		// transfer 模式：动作级转移提示
		if ev.Action != nil && ev.Action.TransferToAgent != nil {
			dest := ev.Action.TransferToAgent.DestAgentName
			if dest != "" {
				s.emitAndRecord(runCtx, conv, runID, newEvent("subagent.enter", runID, map[string]any{"agent": dest, "via": "transfer"}), emit)
			}
		}
		if ev.Output == nil || ev.Output.MessageOutput == nil {
			continue
		}
		mo := ev.Output.MessageOutput
		switch {
		case mo.IsStreaming && mo.MessageStream != nil:
			if mo.Role == schema.User {
				continue
			}
			for {
				chunk, err := mo.MessageStream.Recv()
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					if errors.Is(err, context.Canceled) {
						rc.stopped = true
					} else if errors.Is(err, adk.ErrExceedMaxIterations) {
						// REQ-628-3f9a/M436②：迭代上限→优雅收尾标记（runFinalize 发无工具收尾调用）
						rc.maxIterHit = true
					} else {
						rc.runErr = humanizeRunErr(err.Error(), rc.lastFinish)
					}
					break
				}
				if chunk == nil {
					continue
				}
				if chunk.ReasoningContent != "" {
					rc.emitReasoning(chunk.ReasoningContent)
				}
				if chunk.Content != "" {
					rc.recordDelta(chunk.Content)
				}
				mergeToolCallChunk(rc.toolAgg, chunk.ToolCalls)
				if chunk.ResponseMeta != nil {
					if chunk.ResponseMeta.Usage != nil {
						rc.settleUsageDelta(snapshotUsage(rc.lastUsage), chunk.ResponseMeta.Usage) // REQ-397：差值归因
						rc.lastUsage = chunk.ResponseMeta.Usage
					}
					if chunk.ResponseMeta.FinishReason != "" {
						rc.lastFinish = chunk.ResponseMeta.FinishReason
					}
				}
			}
			// 流结束：先刷正文段（REQ-406①——工具调用边界的中间正文持久化），
			// 再输出聚合完成的 tool.call（含入参 JSON 与 source）
			s.flushTextSegment(rc, conv, runID, emit)
			flushToolCalls(s, rc, conv, runID, rt, emit)
			for k := range rc.toolAgg {
				delete(rc.toolAgg, k)
			}
		case mo.Message != nil && mo.Role == schema.Tool:
			// 工具执行结果（对应发起见 tool.call 事件）
			if rc != nil {
				rc.toolResults++
			}
			data := map[string]any{"tool_name": mo.Message.ToolName, "content": mo.Message.Content}
			if mo.Message.ToolCallID != "" {
				data["tool_call_id"] = mo.Message.ToolCallID
				// REQ-117：工具执行耗时（tool.call 发出 → tool.result 到达）
				if t0, ok := rc.toolCallAt[mo.Message.ToolCallID]; ok {
					data["duration_ms"] = time.Since(t0).Milliseconds()
					delete(rc.toolCallAt, mo.Message.ToolCallID)
				}
			}
			src := rt.SourceOf[mo.Message.ToolName]
			if src != "" {
				data["source"] = src
			}
			// REQ-224/M52（51 号 W1）：tool.result 落库截断——32KB 头 24+尾 8+truncated 标记
			// （http_fetch/kubectl 大输出单行膨胀 SQLite；全文随消息历史按 REQ-201⑤ 剪枝治理）
			if c, ok := data["content"].(string); ok {
				if out, total := truncateToolResult(c); out != c {
					data["content"] = out
					data["truncated"] = true
					data["content_total_bytes"] = total
				}
			}
			// M11 §6.13：save_file 成功 → artifact.saved 事件（对话产物面板数据源）
			if mo.Message.ToolName == "save_file" {
				if fid, name, path, ok := tool.ParseSaveFileResult(mo.Message.Content); ok {
					s.emitAndRecord(runCtx, conv, runID, newEvent("artifact.saved", runID, map[string]any{
						"file_id": fid, "name": name, "path": path,
					}), emit)
				}
			}
			if rc.curAgent != nil { // REQ-557：tool 事件带成员归属（与 subagent.enter/exit 泳道同源）
				if a := rc.curAgent.get(); a != "" {
					data["agent"] = a
				}
			}
			s.emitAndRecord(runCtx, conv, runID, newEvent("tool.result", runID, data), emit)
			// REQ-224 H10：onto_* facade 工具消费命中——逐次落库+ontology.hit 事件（companion.hit 先例推广）
			if src == "ontology:facade" {
				s.recordOntologyHit(rc, conv, runID, mo.Message, emit)
			}
		case mo.Message != nil && mo.Role == schema.Assistant && !mo.IsStreaming:
			// 非流式完整输出（兜底）
			if mo.Message.ReasoningContent != "" {
				rc.emitReasoning(mo.Message.ReasoningContent)
			}
			if mo.Message.Content != "" {
				rc.recordDelta(mo.Message.Content)
			}
			if len(mo.Message.ToolCalls) > 0 {
				s.flushTextSegment(rc, conv, runID, emit) // REQ-406①：工具调用边界刷段
			}
			for _, tc := range mo.Message.ToolCalls {
				emitToolCall(s, rc, conv, runID, rt, tc, emit)
			}
			if mo.Message.ResponseMeta != nil {
				if mo.Message.ResponseMeta.Usage != nil {
					rc.settleUsageDelta(snapshotUsage(rc.lastUsage), mo.Message.ResponseMeta.Usage) // REQ-397：差值归因
					rc.lastUsage = mo.Message.ResponseMeta.Usage
				}
				if mo.Message.ResponseMeta.FinishReason != "" {
					rc.lastFinish = mo.Message.ResponseMeta.FinishReason
				}
			}
		}
	}
}

// Resume 恢复挂起的中断（M11 收尾）：以用户答复按 InterruptCtx.ID 定向恢复 ask_human 中断点，
// 复用 Run 的事件翻译管线；恢复过程若再次中断（如连环提问），照常落新的挂起状态。
func (s *Service) Resume(ctx context.Context, conv *store.Conversation, agent *store.Agent, runID, answer string, debug int, debugPersist bool, emit EmitFn) (*RunResult, error) {
	// REQ-521/M328：恢复路径同闸（恢复进行中的会话再 Resume 同样属并发双跑）
	if err := s.acquireRun(conv.ID); err != nil {
		return nil, err
	}
	defer s.releaseRun(conv.ID)
	if emit == nil {
		emit = func(*Event) {}
	}
	var st interruptState
	if conv.InterruptState == "" || json.Unmarshal([]byte(conv.InterruptState), &st) != nil || st.CheckpointID == "" || st.TargetID == "" {
		return nil, errors.New("该会话没有挂起的中断提问")
	}
	if debug > 0 {
		rec := &debugRecorder{level: DebugLevel(debug), runID: runID, emit: emit}
		if debugPersist { // M17 阶段二：调试事件入库开关（model.step 同步落 run_events）
			rec.record = func(ev *Event) { s.emitAndRecord(ctx, conv, runID, ev, emit) }
		}
		ctx = withDebug(ctx, rec)
	}
	// REQ-224/M52：事件汇挂载（同 runOnce——审批 granted·denied 在恢复重入路径发出）
	agentRef := &agentRef{} // REQ-557：tool 层事件成员归属（runConsumer 构造后接管更新）
	ctx = tool.WithEventSink(ctx, func(t string, data map[string]any) {
		if data == nil {
			data = map[string]any{}
		}
		if a := agentRef.get(); a != "" {
			if _, dup := data["agent"]; !dup {
				data["agent"] = a // approval.granted/denied、hook.denied 等成员归属（未知成员不加字段）
			}
		}
		s.emitAndRecord(context.Background(), conv, runID, newEvent(t, runID, data), emit)
	})
	// REQ-354/P2·G4：调用者身份入 ctx（同 runOnce——恢复重入路径的工具调用同源可审计）
	if agent != nil {
		ctx = tool.WithCaller(ctx, tool.CallerInfo{
			AgentID: agent.ID, AgentName: agent.Name, ConversationID: conv.ID, Scope: conv.Scope,
		})
	}
	// REQ-668-79d0/M478-79d0：挂起恢复=续跑语义——沿用挂起前运行写的任务清单
	ctx = tool.WithTodoRun(ctx, tool.TodoRunInfo{RunID: runID, Inherit: true})

	rt, err := s.Assembler.Assemble(ctx, agent, conv)
	if err != nil {
		return nil, err
	}
	res := &RunResult{}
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

	start := time.Now()
	startData := map[string]any{
		"conversation_id": conv.ID, "agent_name": rt.AgentName, "model": rt.ModelLabel,
		"backend": "inprocess", "resumed": true,
	}
	if apMode, apSrc := effectiveApprovalPolicy(agent, conv); apMode != "" || apSrc != "agent" {
		startData["tool_approval"] = map[string]any{"mode": apMode, "source": apSrc}
	}
	// REQ-291：恢复路径同构落运行配置审计两键（口径与 runOnce 一致）
	if agent.Temperature != nil {
		startData["temperature"] = *agent.Temperature
	}
	if agent.MaxTokens != nil {
		startData["max_tokens"] = *agent.MaxTokens
	}
	if agent.MaxIteration > 0 { // REQ-311 A4：恢复路径同构透出生效迭代上限
		startData["max_iteration_effective"] = normalizeMaxIter(agent.MaxIteration)
	}
	// REQ-311 A2 口径：debug≥1 恒含 instruction 全文与分段（与 runOnce 一致）
	if debug >= 1 && rt.Snapshot != nil {
		startData["assembly"] = rt.Snapshot
	}
	if len(rt.TaskUpstream) > 0 { // REQ-655-8c1b：恢复路径同构带出上游交付留痕
		startData["task_upstream"] = rt.TaskUpstream
	}
	s.emitAndRecord(runCtx, conv, runID, newEvent("run.started", runID, startData), emit)
	// 先清挂起状态：恢复过程中若再次中断，handleInterrupted 会写入新状态
	_ = s.Store.SetConversationInterruptState(conv.ID, "", "resume:"+runID)
	s.emitAndRecord(runCtx, conv, runID, newEvent("state.changed", runID, map[string]any{
		"field": "interrupt_state", "reason": "resume",
	}), emit)

	// REQ-385/M181：恢复执行两路——TurnLoop（默认）经 GenResume 定向恢复（ResumeParams 同构
	// Runner.ResumeWithParams；checkpointID=挂起锚点 st.CheckpointID，框架自动加载）；旧路径
	// 直调 Runner.ResumeWithParams。两路互斥（防双恢复）。
	obs := &obsHandler{level: DebugLevel(debug)}
	rc := newRunConsumer(s, runCtx, conv, runID, rt, emit, start, debugPersist, agentRef)
	// Consume may interrupt again before it returns. Register the persisted
	// checkpoint first so every new interruption uses the active framework key.
	s.cpAnchors.Store(conv.ID, st.CheckpointID)
	if turnLoopEnabled() && rt.Workflow == nil {
		s.runTurnLoop(runCtx, rc, conv, agent, rt, runID, st.CheckpointID, nil, &adk.ResumeParams{
			Targets: map[string]any{st.TargetID: answer},
		}, obs, true)
	} else {
		iter, rerr := rt.Runner.ResumeWithParams(runCtx, st.CheckpointID, &adk.ResumeParams{
			Targets: map[string]any{st.TargetID: answer},
		}, adk.WithCallbacks(obs)) // REQ-453/M249 观测面同门控
		if rerr != nil {
			s.emitAndRecord(runCtx, conv, runID, newEvent("run.error", runID, map[string]any{
				"code": "resume_failed", "message": rerr.Error(), "elapsed_ms": time.Since(start).Milliseconds(),
			}), emit)
			return nil, rerr
		}
		rc.consume(iter)
	}
	rc.subagentLeave(rc.lastAgent)

	// REQ-390①/M186：Resume 收尾走同一 runFinalize（漂移消除）——VerifyOnStop=false 如实保留
	// 「Resume 不跑 verify 背压」的既有行为分叉（对齐口径随 REQ-388 C4 轮评估）；
	// finish_reason 注入与 runOnce 对齐（原 Resume 缺失=漂移缺陷顺修，事件载荷增键向后兼容）
	return s.runFinalize(runCtx, rc, conv, agent, runID, start, emit, res, finalizeOpts{
		VerifyOnStop:   false,
		InvariantCheck: false,
	}), nil
}

// usageSnapshot REQ-397/M193：模型步 usage 快照（差值归因基线）。
type usageSnapshot struct {
	Prompt     int
	Completion int
	Total      int
}

// snapshotUsage 当前 lastUsage 快照（nil 安全）。
func snapshotUsage(u *schema.TokenUsage) *usageSnapshot {
	if u == nil {
		return nil
	}
	return &usageSnapshot{Prompt: u.PromptTokens, Completion: u.CompletionTokens, Total: u.TotalTokens}
}

// settleUsageDelta REQ-397：模型步 usage 更新时结算未决 tool_call 的差值归因——
// 快照基线（发起该调用的模型步）与新步 usage 之差≈「工具结果喂回模型」的增量消耗；
// 同步并行的 N 个调用均摊差值（余数归首个）。工具名聚合入 toolUsageAgg（run.finished 透出）。
func (rc *runConsumer) settleUsageDelta(prev *usageSnapshot, cur *schema.TokenUsage) {
	if cur == nil {
		return
	}
	if len(rc.toolCallUsage) == 0 {
		return
	}
	delta := 0
	if prev != nil {
		delta = cur.TotalTokens - prev.Total
	} else {
		delta = cur.TotalTokens
	}
	if delta < 0 {
		delta = 0
	}
	names := make([]string, 0, len(rc.toolCallUsage))
	// 配对工具名：toolAgg 流式聚合（未 flush 时）或事件期已知名——经 toolCallArg 不可得名字，
	// 用 pendingToolCall 聚合的名称（flushToolCalls 已清空则回退 unknown）
	for id := range rc.toolCallUsage {
		names = append(names, id)
	}
	sort.Strings(names)
	per := 0
	if len(names) > 0 {
		per = delta / len(names)
	}
	rem := delta
	for i, id := range names {
		d := per
		if i == 0 {
			d = delta - per*(len(names)-1) // 余数归首个
		}
		rem -= d
		// 工具名：toolAgg 现存优先（流式未 flush），否则 unknown（如实标注）
		toolName := "unknown"
		for _, p := range rc.toolAgg {
			if p.ID == id && p.Name != "" {
				toolName = p.Name
				break
			}
		}
		rc.toolUsageAgg[toolName] += d
		// REQ-557/M364：成员维度归因（同点同构 toolUsageAgg）——lastAgent 由 trackAgent 单点维护
		//（发射点归属 vs 聚合栈推断：栈推断在 steer 抢占/并行调用下漂移，泳道同源更可靠）；
		// 无成员上下文归 root（诚实计入，107 §8.5 边界）
		agent := rc.lastAgent
		if agent == "" {
			agent = rc.rootAgent
		}
		if agent != "" {
			rc.agentUsageAgg[agent] += d
		}
		delete(rc.toolCallUsage, id)
	}
	_ = rem
}

// flushTextSegment REQ-406①/M202：正文分段持久化——buf 自上次落点以来的增量作为
// message.segment 事件落库（回放重建交错正文；与 message.delta 按门控落库互补——
// segment 按模型步边界有界存储，delta 逐 token 仅调试档）。emitAndRecord 恒落库。
func (s *Service) flushTextSegment(rc *runConsumer, conv *store.Conversation, runID string, emit EmitFn) {
	if rc == nil || len(rc.buf) <= rc.segmentMark {
		return
	}
	seg := string(rc.buf[rc.segmentMark:])
	rc.segmentMark = len(rc.buf)
	if strings.TrimSpace(seg) == "" {
		return
	}
	s.emitAndRecord(rc.ctx, conv, runID, newEvent("message.segment", runID, map[string]any{
		"text": seg, "seq": rc.segSeq,
	}), emit)
	rc.segSeq++
}

// pendingToolCall 流式 tool_calls 增量聚合（Index -> 名称/参数累积）。
type pendingToolCall struct {
	ID   string
	Name string
	Args strings.Builder
}

// mergeToolCallChunk 合并流式 tool_calls 增量分片。
func mergeToolCallChunk(agg map[int]*pendingToolCall, tcs []schema.ToolCall) {
	for _, tc := range tcs {
		idx := 0
		if tc.Index != nil {
			idx = *tc.Index
		}
		p := agg[idx]
		if p == nil {
			p = &pendingToolCall{}
			agg[idx] = p
		}
		if tc.ID != "" && p.ID == "" {
			p.ID = tc.ID
		}
		if tc.Function.Name != "" {
			p.Name = tc.Function.Name // 名称一次性到达
		}
		p.Args.WriteString(tc.Function.Arguments) // 参数为增量分片
	}
}

// flushToolCalls 输出聚合完成的 tool.call 事件（含入参 JSON 与 source）。
func flushToolCalls(s *Service, rc *runConsumer, conv *store.Conversation, runID string, rt *BuildResult, emit EmitFn) {
	for _, p := range rc.toolAgg {
		if p.Name == "" {
			continue
		}
		emitToolCall(s, rc, conv, runID, rt, schema.ToolCall{
			ID: p.ID, Function: schema.FunctionCall{Name: p.Name, Arguments: p.Args.String()},
		}, emit)
	}
}

// emitToolCall 输出模型发起的工具调用事件（含入参 JSON 字符串与 source 标注）。
func emitToolCall(s *Service, rc *runConsumer, conv *store.Conversation, runID string, rt *BuildResult, tc schema.ToolCall, emit EmitFn) {
	if rc != nil {
		rc.toolCalls++
		if tc.ID != "" && rc.toolCallAt != nil {
			rc.toolCallAt[tc.ID] = time.Now()
			if rc.toolCallArg != nil {
				rc.toolCallArg[tc.ID] = tc.Function.Arguments
			}
			if rc.toolCallUsage != nil {
				rc.toolCallUsage[tc.ID] = snapshotUsage(rc.lastUsage) // REQ-397：发起步 usage 基线
			}
		}
	}
	data := map[string]any{"tool_name": tc.Function.Name, "arguments": tc.Function.Arguments}
	if tc.ID != "" {
		data["tool_call_id"] = tc.ID
	}
	if rt != nil {
		if src := rt.SourceOf[tc.Function.Name]; src != "" {
			data["source"] = src
			// M8 §11：本体查询事件语义——onto_* 工具（source=ontology:facade）附加 profile/via
			if src == "ontology:facade" && conv != nil && conv.RuntimeProfileID != nil {
				data["profile_id"] = *conv.RuntimeProfileID
				data["via"] = "mcp"
			}
		}
	}
	ctx := context.Background()
	if rc != nil {
		ctx = rc.ctx
		if rc.curAgent != nil { // REQ-557：tool 事件带成员归属（泳道同源）
			if a := rc.curAgent.get(); a != "" {
				data["agent"] = a
			}
		}
	}
	s.emitAndRecord(ctx, conv, runID, newEvent("tool.call", runID, data), emit)
}

// workflowNodeIndex REQ-205/M40：节点在清单中的序（1 起；未知节点 0）。
func workflowNodeIndex(wf *WorkflowMeta, node string) int {
	for i, n := range wf.Nodes {
		if n == node {
			return i + 1
		}
	}
	return 0
}

// ErrConversationBusy 会话已有进行中的运行（REQ-521/M328 并发闸——与 A2A REQ-441④ Busy 闸
// 同构语义；handler 层映射 409）。
var ErrConversationBusy = errors.New("conversation busy: 该会话已有进行中的运行")

// acquireRun REQ-521/M328 并发运行闸：同会话单运行占位（检查+置位同锁段原子化——并发 Run
// 同会话恰一成功一 ErrConversationBusy）。Run/Resume 入口 acquire、defer release。
func (s *Service) acquireRun(conversationID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running[conversationID] {
		return ErrConversationBusy
	}
	if s.running == nil { // 测试字面量构造（&Service{Store: st}）nil map 防御
		s.running = map[string]bool{}
	}
	s.running[conversationID] = true
	return nil
}

func (s *Service) releaseRun(conversationID string) {
	s.mu.Lock()
	delete(s.running, conversationID)
	s.mu.Unlock()
}

// IsRunning 会话是否有进行中的运行（REQ-224① 状态机抽象 phase=running 判据；REQ-521 起
// running 占位（Run 全生命周期）与 cancels 注册（装配后）任一即活跃）。
func (s *Service) IsRunning(conversationID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running[conversationID] {
		return true
	}
	_, ok := s.cancels[conversationID]
	return ok
}

// Stop 停止对话正在进行的运行。
func (s *Service) Stop(conversationID string) bool {
	s.mu.Lock()
	cancel, ok := s.cancels[conversationID]
	s.mu.Unlock()
	if ok {
		cancel()
	}
	return ok
}

// truncateToolResult REQ-224/M52（51 号 W1）：tool.result 内容截断——阈值 32KB，
// 头 24KB + 尾 8KB（rune 安全切边），中段以标记省略；未超限原样返回。
func truncateToolResult(content string) (string, int) {
	const threshold = 32 * 1024
	const head = 24 * 1024
	const tail = 8 * 1024
	total := len(content)
	if total <= threshold {
		return content, total
	}
	headB := string(runeSafeCutBack([]byte(content[:head])))
	tailB := string(runeSafeCutFwd([]byte(content[total-tail:])))
	return headB + "\n…[truncated " + fmt.Sprint(total-threshold) + " bytes]…\n" + tailB, total
}

// runeSafeCutBack 向后回退到 UTF-8 边界（头段截边）。
func runeSafeCutBack(b []byte) []byte {
	for len(b) > 0 && !utf8.RuneStart(b[len(b)-1]) {
		b = b[:len(b)-1]
	}
	return b
}

// runeSafeCutFwd 向前进到 UTF-8 边界（尾段截边）。
func runeSafeCutFwd(b []byte) []byte {
	for len(b) > 0 && !utf8.RuneStart(b[0]) {
		b = b[1:]
	}
	return b
}

func (s *Service) emitAndRecord(_ context.Context, conv *store.Conversation, runID string, ev *Event, emit EmitFn) {
	emit(ev)
	re := &store.RunEvent{ConversationID: conv.ID, RunID: runID, Type: ev.Type, Data: string(ev.Data), SchemaVersion: store.EventSchemaVersion}
	if _, err := s.Store.InsertEvent(re); err != nil {
		log.Printf("[chat] record run event: %v", err)
	}
	// REQ-637-6740：生命周期事件分发到观察器（事件先落库——时间线上 run 事件先于任务状态记录）
	if len(s.RunObservers) > 0 {
		s.dispatchLifecycle(conv, runID, ev)
	}
}

// engineeringDefaultsData REQ-582/M397 继承来源事件数据（REQ-638-cf06 T3 wire 键切换：
// engineering_defaults.engineering_id/engineering_name；旧 workspace_* 键随 T3 摘除）。
func engineeringDefaultsData(st *store.Store, engID string) map[string]any {
	data := map[string]any{"engineering_id": engID}
	if eng, err := st.GetEngineering(engID); err == nil {
		data["engineering_name"] = eng.Name
	}
	return data
}

// AssembleSummary 供 API 返回 agent 概要信息（模型标签）。
func (s *Service) AssembleSummary(ctx context.Context, agent *store.Agent) (string, error) {
	rt, err := s.Assembler.Assemble(ctx, agent, &store.Conversation{})
	if err != nil {
		return "", err
	}
	return rt.ModelLabel, nil
}

// Running 会话是否有活跃 Run（REQ-204/M39 C5 调度器跳过判断用）。
func (s *Service) Running(convID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.cancels[convID]
	return ok
}
