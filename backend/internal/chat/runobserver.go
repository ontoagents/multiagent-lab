package chat

// REQ-637-6740/M445-6740 运行生命周期观察钩子与任务状态联动（124 号 §4.2 D3）：状态联动挂**核心运行路径**，
// 不挂任务发起入口——绑定会话可以从项目页直接发消息、被定时续跑唤醒，只在任务入口挂钩会漏。
//
// 分发点在 emitAndRecord：单路运行的全部生命周期事件都经它（runOnce/Resume/暂停续跑/外部推理后端/
// 沙箱透传五处 run.started 发射点、runFinalize 全部分支、迭代上限优雅收尾），钩子不逐点散挂——
// 新增运行路径自动覆盖。未登记观察器=零行为变化；TaskRunObserver 对非任务会话自行短路。

import (
	"context"
	"encoding/json"
	"log"
	"strings"

	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// RunObserver 运行生命周期观察器。实现须不做长阻塞——回调同步跑在运行 goroutine 上；panic 由分发处兜住。
type RunObserver interface {
	// OnRunStarted 会话的一次运行开始（run.started）。
	OnRunStarted(conv *store.Conversation, runID string)
	// OnRunTerminal 会话的一次运行到终态。reason 与 run.finished/run.error 事件同值：
	// completed | interrupted | stopped | paused | verify_failed | max_iterations | error。
	OnRunTerminal(conv *store.Conversation, runID, reason string)
}

// dispatchLifecycle 生命周期事件分发到观察器（其余事件类型零开销返回）。终态原因取事件载荷的
// reason——与前端看到的是同一份词表；run.error 恒 error；run.finished 原因缺失或不在词表按 error 回执
// （宁可让任务进「等你·失败」交人处理，不让它卡在进行中）。
func (s *Service) dispatchLifecycle(conv *store.Conversation, runID string, ev *Event) {
	if conv == nil || ev == nil || len(s.RunObservers) == 0 {
		return
	}
	started, reason := false, ""
	switch ev.Type {
	case EventRunStarted:
		started = true
	case EventRunFinished:
		// 两种载荷形状都认：进程内路径原因在顶层；沙箱透传路径（runDocker）的载荷是 agentd
		// 平台信封 {type,run_id,ts,data:{…}}，原因在内层。
		var d struct {
			Reason string `json:"reason"`
			Data   struct {
				Reason string `json:"reason"`
			} `json:"data"`
		}
		if err := json.Unmarshal(ev.Data, &d); err != nil {
			log.Printf("[chat] run observer: 解析 run.finished 载荷失败: %v", err)
		}
		reason = d.Reason
		if reason == "" {
			reason = d.Data.Reason
		}
		if !knownRunReason(reason) {
			log.Printf("[chat] run observer: run.finished 原因 %q 不在词表，按 error 回执", reason)
			reason = store.RunError
		}
	case EventRunError:
		reason = store.RunError
	default:
		return
	}
	for _, o := range s.RunObservers {
		if o == nil {
			continue
		}
		func() {
			defer func() {
				if r := recover(); r != nil {
					log.Printf("[chat] run observer panic（已兜，不影响运行）: %v", r)
				}
			}()
			if started {
				o.OnRunStarted(conv, runID)
			} else {
				o.OnRunTerminal(conv, runID, reason)
			}
		}()
	}
}

func knownRunReason(r string) bool {
	switch r {
	case store.RunCompleted, store.RunInterrupted, store.RunStopped, store.RunPaused,
		store.RunVerifyFailed, store.RunMaxIterations:
		return true
	}
	return false
}

// RecordRunError 运行前失败补记（REQ-637-6740）：Run 在 run.started 之前失败（并发闸／装配失败／保存
// 消息失败）不产生终态事件。任务运行发起方据此把 run.error 落库并分发给观察器——时间线可见、
// 任务经钩子回执「等你·失败」。ev 须为 run.error 事件且带 run_id。
func (s *Service) RecordRunError(conv *store.Conversation, ev *Event) {
	if conv == nil || ev == nil {
		return
	}
	s.emitAndRecord(context.Background(), conv, ev.RunID, ev, func(*Event) {})
}

// TaskRunObserver RunObserver 的实现：把绑定会话（conversation.task_id 非空）的运行生命周期翻译成
// 任务状态机事件（124 号 §4.2 转移表，store.NextStatus）。任务状态只经 ApplyTaskEvent 改。
type TaskRunObserver struct {
	Store *store.Store
	// OnChildTransition REQ-642-c3b2/M450-c3b2 T7：子任务状态变化回调（含 parent_id 的任务）——
	// api 接线做父任务状态上卷与阶段门检测。nil=不回调。
	OnChildTransition func(taskID, from, to string)
}

// NewTaskRunObserver 构造任务状态联动观察器（登记到 Service.RunObservers 即生效）。
func NewTaskRunObserver(st *store.Store) *TaskRunObserver {
	return &TaskRunObserver{Store: st}
}

func (o *TaskRunObserver) taskIDOf(conv *store.Conversation) (string, bool) {
	if o == nil || o.Store == nil || conv == nil || conv.TaskID == nil || *conv.TaskID == "" {
		return "", false
	}
	return *conv.TaskID, true
}

// OnRunStarted run.started → 进行中（幂等：覆盖「答复后恢复」「打回后再跑」「项目页直接发消息」）。
func (o *TaskRunObserver) OnRunStarted(conv *store.Conversation, runID string) {
	taskID, ok := o.taskIDOf(conv)
	if !ok {
		return
	}
	if _, _, err := o.Store.ApplyTaskEvent(taskID, store.TaskEvent{Kind: store.EvRunStarted}, store.ActorSystem, runID); err != nil {
		log.Printf("[task] run %s started: 应用状态失败: %v", runID, err)
	}
}

// OnRunTerminal 运行终态 → 任务状态：
//   - interrupted：按落库的挂起子类细分等你（ask_human→等回答 / approval→等审批 / conflict→等裁决）；
//   - completed：绑定会话仍有运行中的后台委派则不转移（等协调者自动回喂，REQ-640）；否则
//     人工确认任务转「等你·待确认交付」、自动确认任务转已完成；
//   - verify_failed / max_iterations → 等你·待确认交付；error → 等你·失败；stopped / paused → 待开始。
//
// 交付型终态（completed / verify_failed / max_iterations）同轮组装交付卡落 task.deliverable
// （REQ-639-9ff3/M447-9ff3，124 号 §4.4：末条助手消息解析交付块，解析失败走兜底 structured=false）。
func (o *TaskRunObserver) OnRunTerminal(conv *store.Conversation, runID, reason string) {
	taskID, ok := o.taskIDOf(conv)
	if !ok {
		return
	}
	ev := store.TaskEvent{Kind: store.EvRunFinished, Reason: reason}
	// REQ-642 T7：计划驱动父任务的交付型收束闸——编排器轮次（出路线图/落实阶段）的运行收束不改父任务
	// 状态也不落父任务交付卡（各子任务有自己的卡；父任务转移由计划工具与阶段门驱动）：
	//   路线图待确认（waiting·decision）→保持，交预览门；阶段链在跑（有未完子任务）→保持进行中；
	//   全部子任务终态后的收束（整体确认打回后的重交付轮）→正常走交付转移。
	planHold := false
	if reason == store.RunCompleted || reason == store.RunVerifyFailed || reason == store.RunMaxIterations {
		if t, err := o.Store.GetTask(taskID); err == nil && t.ParentID == "" {
			if plan, _ := store.ParseStagePlan(t.Plan); plan != nil && plan.Split {
				if t.Status == store.TaskWaiting && t.WaitingKind == store.WaitDecision {
					planHold = true
				} else if n, err := o.Store.ParentUnfinishedChildren(t.ID); err == nil && n > 0 {
					planHold = true
				}
			}
		}
	}
	if !planHold {
		switch reason {
		case store.RunInterrupted:
			// 挂起状态在终态事件之前已落库（handleInterrupted 先存后发 run.interrupted）；传入的会话对象是
			// 运行启动时的快照，这里回读最新值。
			if latest, err := o.Store.GetConversation(conv.ID); err == nil {
				var st interruptState
				if json.Unmarshal([]byte(latest.InterruptState), &st) == nil {
					ev.Wait = store.WaitKindOfRunInterrupt(st.Kind)
				}
			}
		case store.RunCompleted:
			ev.DelegatesRunning = o.delegatesRunning(conv.ID)
		}
		if got, applied, err := o.Store.ApplyTaskEvent(taskID, ev, store.ActorSystem, runID); err != nil {
			log.Printf("[task] run %s terminal(%s): 应用状态失败: %v", runID, reason, err)
		} else if applied {
			log.Printf("[task] %s run %s 终态 %s", taskID, runID, reason)
			// REQ-642 T7：子任务状态变化→父任务上卷＋阶段门（api 接线）
			if o.OnChildTransition != nil {
				o.OnChildTransition(taskID, string(ev.Kind), got.Status)
			}
		}
	}
	// 交付卡（交付型终态才组装——stopped/paused/interrupted/error 无「交付」语义）；计划驱动父任务
	// 在收束闸内不落（同上——父任务的「交付」语义在整体确认，由阶段门驱动）
	if !planHold && (reason == store.RunCompleted || reason == store.RunVerifyFailed || reason == store.RunMaxIterations) {
		o.saveDeliverable(taskID, conv.ID, runID, reason)
	}
}

// saveDeliverable 组装并落最近一次交付卡（124 号 §4.4）：末条非空 assistant 消息＋本轮
// artifact.saved 事件产物＋会话 todo_json 未完成项（兜底 unfinished 来源）。
func (o *TaskRunObserver) saveDeliverable(taskID, convID, runID, reason string) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[task] 交付卡组装 panic（已兜，不影响状态）: %v", r)
		}
	}()
	mark := ""
	if reason == store.RunVerifyFailed || reason == store.RunMaxIterations {
		mark = reason
	}
	var text string
	if msgs, err := o.Store.ListMessages(convID); err == nil {
		for i := len(msgs) - 1; i >= 0; i-- {
			if msgs[i].Role == "assistant" && strings.TrimSpace(msgs[i].Content) != "" {
				text = msgs[i].Content
				break
			}
		}
	}
	var savedPayloads []string
	if events, _, err := o.Store.ListEventsQ(convID, store.EventQuery{RunID: runID, Type: "artifact.saved", Order: "asc", Limit: deliverableArtifactScanCap}); err == nil {
		for _, e := range events {
			savedPayloads = append(savedPayloads, e.Data)
		}
	}
	// REQ-668-79d0/M478-79d0：兜底未完成项只认本次运行写的清单（会话清单可能属于更早的运行——
	// 归属未知或不符都不读，防后一轮交付卡挂上前一轮遗留项）
	todoUnfinished := func() []string {
		if conv, err := o.Store.GetConversation(convID); err == nil && runID != "" && conv.TodoRunID == runID {
			return TodoUnfinishedTitles(conv.TodoJSON)
		}
		return nil
	}()
	d := BuildDeliverable(runID, text, ParseArtifactSavedEvents(savedPayloads), todoUnfinished, mark)
	if err := o.Store.SetTaskDeliverable(taskID, d); err != nil {
		log.Printf("[task] %s 交付卡落库失败: %v", taskID, err)
	}
}

// deliverableArtifactScanCap 交付卡产物事件扫描上限（并列 ≤50 由 cappedList 二次收紧）。
const deliverableArtifactScanCap = 100

// delegatesRunning 会话名下是否仍有运行中的后台委派（conversation_delegate.status=running）。
func (o *TaskRunObserver) delegatesRunning(convID string) bool {
	ds, err := o.Store.ListDelegatesByParent(convID)
	if err != nil {
		return false
	}
	for _, d := range ds {
		if d.Status == "running" {
			return true
		}
	}
	return false
}

// ReconcileOnStart 启动对账（须在服务开始接受运行之前调用）：进程重启掐断的运行收不到终态事件，
// 状态为进行中的任务回「待开始」。返回回退的任务数。
func (o *TaskRunObserver) ReconcileOnStart() int {
	if o == nil || o.Store == nil {
		return 0
	}
	n, err := o.Store.ReconcileInterruptedTaskRuns()
	if err != nil {
		log.Printf("[task] 启动对账失败（不影响启动）: %v", err)
		return 0
	}
	if n > 0 {
		log.Printf("[task] 启动对账：%d 个进行中任务因服务重启回退为待开始", n)
	}
	return n
}
