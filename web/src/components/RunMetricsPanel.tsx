import type { ReactNode } from 'react'
import { Typography } from 'antd'

/** 过程账本指标区块的三出料字段（REQ-557/M364；REQ-657-2230 的聚合指标沿用同一形状） */
export interface MetricsLike {
  run_id?: string
  event_count: number
  participation?: { agent: string; total_tokens: number; tool_calls: number; duration_ms: number }[]
  interventions?: {
    approval_requests?: number
    approval_granted?: number
    approval_denied?: number
    interrupted_by_kind?: Record<string, number>
    steer_pushed?: number
    hook_denied?: number
    run_preempted?: number
  }
  phases?: { elapsed_ms?: number; workflow_nodes?: { name: string; duration_ms: number; open?: boolean }[] }
}

/** 过程账本指标区块（REQ-557/M364 三出料：参与度／介入频次／工作流节点耗时——后端派生，前端不复算）。
 *  REQ-657-2230 自轨迹抽屉抽出成组件：单 run 指标与父任务级过程视图共用。 */
export default function RunMetricsPanel({
  metrics,
  error,
  loading,
  summary,
  testid,
}: {
  metrics: MetricsLike | null
  error?: string | null
  loading?: boolean
  /** 标题旁的一行摘要（单 run＝run 标识与耗时；过程视图＝运行数与跨度） */
  summary?: ReactNode
  testid?: string
}) {
  const parts = metrics?.participation ?? []
  const iv = metrics?.interventions ?? {}
  const nodes = metrics?.phases?.workflow_nodes ?? []
  const kinds = iv.interrupted_by_kind ? Object.entries(iv.interrupted_by_kind) : []
  return (
    <div className="rm-panel" data-testid={testid}>
      {error ? (
        <Typography.Text type="secondary" className="rm-note">{error}</Typography.Text>
      ) : loading ? (
        <Typography.Text type="secondary" className="rm-note">指标加载中…</Typography.Text>
      ) : metrics ? (
        <div className="rm-body">
          <div>
            <span className="rm-title">过程指标</span>
            {summary && (
              <Typography.Text type="secondary" className="rm-summary">{summary}</Typography.Text>
            )}
          </div>
          {parts.length > 0 && (
            <div>
              <div className="rm-label">参与度（token 归因 · 工具调用 · 在位时长）</div>
              {parts.map((p) => (
                <div key={p.agent} className="rm-line">
                  {p.agent}：{p.total_tokens} tok · {p.tool_calls} 次工具 · {p.duration_ms}ms
                </div>
              ))}
            </div>
          )}
          <div>
            <div className="rm-label">介入频次</div>
            <div className="rm-line">
              审批 {iv.approval_requests ?? 0}（批准 {iv.approval_granted ?? 0}/拒绝 {iv.approval_denied ?? 0}）· 插话 {iv.steer_pushed ?? 0} · 守卫拦截 {iv.hook_denied ?? 0} · 抢占 {iv.run_preempted ?? 0}
              {kinds.length > 0 && <> · 挂起 {kinds.map(([k, v]) => `${k}×${v}`).join('、')}</>}
            </div>
          </div>
          {nodes.length > 0 && (
            <div>
              <div className="rm-label">工作流节点耗时</div>
              {nodes.map((n, i) => (
                <div key={i} className="rm-line">{n.name}：{n.duration_ms}ms{n.open ? '（未闭合）' : ''}</div>
              ))}
            </div>
          )}
        </div>
      ) : null}
    </div>
  )
}
