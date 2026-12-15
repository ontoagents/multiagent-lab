package api

// REQ-640-e9c6/M448-e9c6 协调者自动回喂（124 号 §4.6）：DelegateManager.OnParentIdle 触发——
// 仅任务绑定会话启用（存量项目会话零变化 D7），回喂四规则：
//  1. 父会话仍有 running 委派 → 不动（等全部结束——本函数即在该时刻被回调，此处防并发窗口）；
//  2. 协调者已有运行 → 不重复发起（它自己会收）；
//  3. task.wake_count ≥ 上限 → 任务转 waiting+failed（EvWakeLimit），交人处理；
//  4. 否则 wake_count++ 并以固定指令发起一次协调者运行（detached ctx——回调跑在委派 goroutine 上）。
//
// 对应 Multica「成员完成→leader 重触发＋去重」与 Janus「幂等回执——不重复排队」。

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/ontoagents/ontoagents/backend/internal/chat"
	"github.com/ontoagents/ontoagents/backend/internal/store"
	"github.com/ontoagents/ontoagents/backend/internal/tool"
)

// TaskWakeLimit 自动回喂次数上限（124 号 §4.6 护栏默认 5）。
const TaskWakeLimit = 5

// taskWakeInstruction 回喂固定指令（协调者收取全部成员结果并对照验收标准交付；124 号 §4.6）。
const taskWakeInstruction = "后台委派已全部结束。用 delegate_collect 收取全部成员结果，对照验收标准汇总并交付；确需再委派请说明理由。"

// taskStageWakeInstruction 阶段待填实时唤醒编排器的指令（REQ-642 T7／REQ-654-e9bf，124 号 §4.8）：
// 前面的阶段已全部了结，计划里下一个阶段还没有子任务——核对进度并落实它。
const taskStageWakeInstruction = "前面的阶段已全部了结，计划里的下一个阶段还没有子任务。请用 subtask_list 核对进度、用 deliverable_read 读取已完成子任务的交付，然后用 subtask_create 落实该阶段的子任务（可声明依赖、指派负责人）；落实后本轮收束。"

// wakeTaskCoordinator 回喂入口（OnParentIdle 回调）。
func (s *Server) wakeTaskCoordinator(parentConvID string) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[task] 回喂 panic（已兜）: %v", r)
		}
	}()
	conv, err := s.Store.GetConversation(parentConvID)
	if err != nil || conv.TaskID == nil || *conv.TaskID == "" {
		return // 存量会话（D7：仅任务会话启用）
	}
	task, err := s.Store.GetTask(*conv.TaskID)
	if err != nil || task.Status != store.TaskInProgress {
		return // 取消/完成/等你的任务不回喂（状态只由核心路径钩子改，此读为规则闸）
	}
	// 规则 1：仍有运行中委派 → 等（并发窗口——本回调即「最后一个到终态」时触发，仍可能读到
	// 别的委派尚在收尾）
	if ds, err := s.Store.ListDelegatesByParent(parentConvID); err == nil {
		for _, d := range ds {
			if d.Status == "running" {
				return
			}
		}
	}
	// 规则 2：协调者已有运行 → 不重复发起（Janus 幂等回执）
	if s.Chat.Running(parentConvID) {
		return
	}
	// 规则 3：wake_count 达上限 → waiting+failed 交人处理
	if task.WakeCount >= TaskWakeLimit {
		if _, _, err := s.Store.ApplyTaskEvent(task.ID, store.TaskEvent{Kind: store.EvWakeLimit}, store.ActorSystem, ""); err != nil {
			log.Printf("[task] %s 回喂上限落状态失败: %v", task.ID, err)
		}
		log.Printf("[task] %s 自动回喂达上限（%d）——转等你交人处理", task.ID, task.WakeCount)
		return
	}
	// 规则 4：wake_count++ 并发起协调者运行（detached ctx——回调跑在委派 goroutine 上）
	n, err := s.Store.IncrementTaskWakeCount(task.ID)
	if err != nil {
		log.Printf("[task] %s 回喂计数失败: %v", task.ID, err)
		return
	}
	log.Printf("[task] %s 自动回喂（第 %d/%d 次）——发起协调者运行收取成员结果", task.ID, n, TaskWakeLimit)
	s.launchTaskRunDetached(parentConvID, taskWakeInstruction)
}

// launchTaskRunDetached 脱离请求发起一次运行（回喂/无人值守面）：detached ctx 30min 护栏，
// 事件照常落库（时间线经运行卡可见）；运行前失败补记 run.error（任务回执等你·失败）——
// 与 streamTaskRun 同语义，无 SSE 流。
func (s *Server) launchTaskRunDetached(convID, input string) {
	go func() {
		conv, err := s.Store.GetConversation(convID)
		if err != nil {
			return
		}
		runID := store.NewID()
		agent, _, err := s.runTargetAgent(conv)
		if err != nil {
			// 回喂发起失败（如项目无成员）不静默——run.error 补记，任务经钩子回执「等你·失败」交人处理
			s.Chat.RecordRunError(conv, chat.NewErrorEvent(runID, "run_failed", err.Error()))
			return
		}
		agent = chat.ApplyConversationModelOverride(conv, agent)
		runCtx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()
		// REQ-668-79d0/M478-79d0：回喂=续跑语义——协调者沿用本任务运行中的任务清单
		runCtx = tool.WithTodoInherit(runCtx)
		var res *chat.RunResult
		var runErr error
		if conv.PauseState != "" {
			_, res, runErr = s.Chat.ResumePausedRun(runCtx, conv, agent, runID, input, 0, false, nil)
		} else {
			res, runErr = s.Chat.Run(runCtx, conv, agent, runID, input, 0, false, nil)
		}
		if runErr != nil && !errors.Is(runErr, chat.ErrConversationBusy) {
			// 与任务面同语义：运行前失败补记 run.error（观察器回执等你·失败）
			s.Chat.RecordRunError(conv, chat.NewErrorEvent(runID, "run_failed", runErr.Error()))
		}
		s.runFinalizeHooks(conv, agent, runID, res, func(string, any) {})
	}()
}
