import { Drawer, Typography } from 'antd'
import type { ReplayEnvelope } from '../lib/replayFile'
import TaskProcessView from './TaskProcessView'

/**
 * 独立任务整体的离线回放抽屉（REQ-669 迭代）：task_process 回放文件在导入侧重建与活体过程视图同构的
 * 离线视图——节点状态图＋过程线＋聚合指标＋合并回放，数据面全部来自文件（零 API 请求、不写本地库）。
 * 单 run 回放文件不走这里（仍由 EventReplayDrawer 事件步进器承载）。工程任务板与会话轨迹抽屉两个
 * 导入入口共用本组件。
 */
export default function OfflineTaskProcessDrawer({
  env,
  open,
  onClose,
}: {
  env: ReplayEnvelope
  open: boolean
  onClose: () => void
}) {
  const proc = env.toProc()
  return (
    <Drawer
      title={<span data-testid="offline-process-title">{proc.title}（离线回放）</span>}
      open={open}
      onClose={onClose}
      width="76%"
      footer={null}
      data-testid="offline-process-drawer"
    >
      <Typography.Paragraph type="secondary" className="tp-note" data-testid="offline-process-source">
        来源任务：{env.taskId || '（文件未带任务 id）'} · 状态 {proc.status} · 与当前工程数据无关联，仅供查看。
      </Typography.Paragraph>
      <TaskProcessView offline={{ proc, events: env.events, generatedAt: env.generatedAt, honestNote: env.honestNote }} title={proc.title} />
    </Drawer>
  )
}
