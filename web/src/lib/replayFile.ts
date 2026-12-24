import type { ProcessMetrics, ProcessNode, ProcessStage, ReplayTaskMeta, RunEventDTO, TaskProcess } from '../api/types'

/**
 * 回放文件解析（ontoagents-replay v1 信封校验单源——REQ-669-5da8：会话轨迹抽屉与工程任务板两个导入
 * 入口共用；REQ-669 迭代：task_process 全家文件解析出完整对等数据面〔阶段表/节点表/编排器卡/事件计数/
 * 指标〕供离线过程视图重建，单 run 文件只有事件列表照旧；REQ-671-220a：plan_propose 事件原文提取＋
 * task_meta 解析——「存为本地任务」实例化的剧本面）。纯前端行为：只读文件不写本地库。
 * 超前大版本明确拒绝提示而非崩溃；保真度缺口（未记录调试细节）如实随标题提示。
 */

/** 合并事件默认关键类型集（与后端 store.ProcessKeyTypes 同口径——离线过程线默认过滤用；改此处须同步后端） */
export const PROCESS_KEY_TYPES = [
  'run.started', 'run.finished', 'run.error', 'run.interrupted', 'run.resumed', 'run.paused',
  'run.preempted', 'run.warning',
  'message.segment',
  'tool.call', 'tool.result',
  'approval.request', 'approval.granted', 'approval.denied', 'hook.denied',
  'verify.completed', 'verify.failed',
  'conflict.detected', 'conflict.resolved',
  'steer.pushed', 'steer.applied',
  'subagent.enter', 'subagent.exit', 'subagent.delegate',
  'artifact.saved',
]

/** 离线过程视图的数据面：task_process 文件解析出全家结构，单 run 文件只有 events（nodes/stages 为空）。 */
export interface ReplayEnvelope {
  title: string
  events: RunEventDTO[]
  /** scope=task_process（父任务全家合并）——导入侧据此路由到离线过程视图 */
  merged: boolean
  honestNote: string
  taskId: string
  status: string
  stages: ProcessStage[]
  nodes: ProcessNode[]
  orchestrator?: ProcessNode
  metrics?: ProcessMetrics
  eventCount: number
  keyEventCount: number
  generatedAt: string
  /** 文件自带的来源任务标题（不带「离线回放 ·」前缀——实例化预填标题用） */
  sourceTitle: string
  /** REQ-671-220a：task_meta（描述/验收/工作目录/负责人注册表/技能名）——旧版文件没有＝undefined */
  taskMeta?: ReplayTaskMeta
  /**
   * REQ-671-220a：plan_propose 事件的 arguments 原文（字段名与后端 StagePlan 对齐）——实例化的剧本；
   * null=文件里没有计划事件（不可实例化，入口诚实禁用）。计划取最后一次带阶段的提案（打回重提时带
   * 增补节点的整份路线图）；用户在预览卡上手工改过的节点不随文件迁移。
   */
  plan: Record<string, unknown> | null
  /** 事件默认关键过滤（离线过程线用；与后端 ProcessKeyTypes 同口径） */
  isKey: (t: string) => boolean
  /** 直接喂离线过程视图的 TaskProcess 形状 */
  toProc: () => TaskProcess
}

/**
 * 从事件流提取 plan_propose 的 arguments（实例化用剧本）。REQ-671 三迭代（2026-12-24 报障修复）：
 * 事件流忠实记录编排器的**每次**提案调用——被源环境 ValidatePlan 退回的非法尝试（典型：split=false
 * 却携带 stages）也在其中，而落库的任务计划只来自通过校验的那次。原实现取首个命中，会恰好拿到被拒
 * 的首次提案，实例化时被服务端同规则拒绝（「split=false 时不应携带阶段」）。修复规则：
 * ①优先取**最后一次 split=true 的提案**（机制上必已通过校验＝最终落库的计划）；
 * ②全部提案都不拆分（split falsey）时，按源环境实际执行的「不拆分单层」剧本实例化——丢弃从未执行的
 *   stages 残留（原 400 改为可用）；
 * ③split=true 但 stages 为空的残次尝试跳过；全部尝试都解析失败时返回 null（入口诚实禁用）。
 */
function extractPlan(events: RunEventDTO[]): Record<string, unknown> | null {
  let lastRaw: Record<string, unknown> | null = null
  let lastPlan: Record<string, unknown> | null = null
  for (const e of events) {
    if (e.type !== 'tool.call') continue
    let d: any = null
    try {
      d = JSON.parse(e.data ?? '')
    } catch {
      continue
    }
    if (d?.tool_name !== 'plan_propose') continue
    let args: any
    try {
      args = typeof d.arguments === 'string' ? JSON.parse(d.arguments) : d.arguments
    } catch {
      continue
    }
    if (!args || typeof args !== 'object' || Array.isArray(args)) continue
    lastRaw = args
    const stages = Array.isArray(args.stages) ? args.stages : []
    if (args.split && stages.length > 0) lastPlan = args // 遍历完再定——打回重提时编排者会带着增补节点重提整份路线图，最后一次才是最终落库的
  }
  if (lastPlan) return lastPlan
  if (lastRaw && !lastRaw.split) {
    return { ...lastRaw, stages: [] } // 全部提案都不拆分——丢弃被拒的 stages 残留，按单层剧本实例化
  }
  return lastRaw
}

export async function readReplayFile(file: File): Promise<ReplayEnvelope> {
  const env = JSON.parse(await file.text())
  if (env?.format !== 'ontoagents-replay' || typeof env?.format_version !== 'number') {
    throw new Error('不是 ontoagents 回放文件（缺 format 标识）')
  }
  if (env.format_version > 1) {
    throw new Error(`回放文件版本超前（v${env.format_version} > 本端 v1）——请升级平台后导入`)
  }
  if (!Array.isArray(env.events) || env.events.length === 0) {
    throw new Error('回放文件无事件（events 为空）')
  }
  const fid = env.fidelity ?? {}
  const keySet: Set<string> = new Set(PROCESS_KEY_TYPES)
  const events = env.events as RunEventDTO[]
  return {
    title: `离线回放 · ${env.source?.title ?? '（无标题）'} · ${events.length} 事件`,
    events,
    merged: env.source?.scope === 'task_process',
    honestNote: fid.message_delta === false ? '（未记录调试细节）' : '',
    taskId: env.source?.task_id ?? '',
    status: env.source?.status ?? 'done',
    stages: Array.isArray(env.stages) ? env.stages : [],
    nodes: Array.isArray(env.nodes) ? env.nodes : [],
    orchestrator: env.orchestrator ?? undefined,
    metrics: env.metrics,
    eventCount: typeof env.event_count === 'number' ? env.event_count : events.length,
    keyEventCount: typeof env.key_event_count === 'number' ? env.key_event_count : 0,
    generatedAt: typeof env.generated_at === 'string' ? env.generated_at : '',
    sourceTitle: env.source?.title ?? '（无标题）',
    taskMeta: env.task_meta && typeof env.task_meta === 'object' ? (env.task_meta as ReplayTaskMeta) : undefined,
    plan: extractPlan(events),
    isKey: (t: string) => keySet.has(t),
    toProc: () => ({
      task_id: env.source?.task_id ?? '',
      title: env.source?.title ?? '（无标题）',
      status: (env.source?.status ?? 'done') as TaskProcess['status'],
      waiting_kind: '',
      stages: Array.isArray(env.stages) ? env.stages : [],
      nodes: Array.isArray(env.nodes) ? env.nodes : [],
      orchestrator: env.orchestrator ?? undefined,
      metrics: env.metrics,
      event_count: typeof env.event_count === 'number' ? env.event_count : events.length,
      key_event_count: typeof env.key_event_count === 'number' ? env.key_event_count : 0,
      exportable: true,
    }),
  }
}
