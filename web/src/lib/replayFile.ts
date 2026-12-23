import type { ProcessMetrics, ProcessNode, ProcessStage, RunEventDTO, TaskProcess } from '../api/types'

/**
 * 回放文件解析（ontoagents-replay v1 信封校验单源——REQ-669-5da8：会话轨迹抽屉与工程任务板两个导入
 * 入口共用；REQ-669 迭代：task_process 全家文件解析出完整对等数据面〔阶段表/节点表/编排器卡/事件计数/
 * 指标〕供离线过程视图重建，单 run 文件只有事件列表照旧）。纯前端行为：只读文件不写本地库。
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
  /** 事件默认关键过滤（离线过程线用；与后端 ProcessKeyTypes 同口径） */
  isKey: (t: string) => boolean
  /** 直接喂离线过程视图的 TaskProcess 形状 */
  toProc: () => TaskProcess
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
