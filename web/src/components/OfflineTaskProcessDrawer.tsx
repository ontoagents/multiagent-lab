import { useState } from 'react'
import { Button, Drawer, Tooltip, Typography } from 'antd'
import { SaveOutlined } from '@ant-design/icons'
import type { ReplayEnvelope } from '../lib/replayFile'
import SaveReplayTaskModal from './SaveReplayTaskModal'
import TaskProcessView from './TaskProcessView'

/**
 * 独立任务整体的离线回放抽屉（REQ-669 迭代）：task_process 回放文件在导入侧重建与活体过程视图同构的
 * 离线视图——节点状态图＋过程线＋聚合指标＋合并回放，数据面全部来自文件（零 API 请求、不写本地库）。
 * 单 run 回放文件不走这里（仍由 EventReplayDrawer 事件步进器承载）。工程任务板与会话轨迹抽屉两个
 * 导入入口共用本组件。
 * REQ-671-220a：在查看之上提供显式实例化动作「存为本地任务（待运行）」——仅 task_process 且文件带
 * plan_propose 计划事件时可用（剧本面齐备）；映射 UI 见 SaveReplayTaskModal，诚实口径随弹窗展示。
 */
export default function OfflineTaskProcessDrawer({
  env,
  open,
  onClose,
  defaultEngineeringId,
  onCreated,
}: {
  env: ReplayEnvelope
  open: boolean
  onClose: () => void
  /** 实例化弹窗的工程预选（工程任务板入口传当前工程；轨迹抽屉入口不传） */
  defaultEngineeringId?: string
  /** 建成回调（工程任务板入口深链新任务详情；缺省仅 toast） */
  onCreated?: (taskId: string) => void
}) {
  const [saveOpen, setSaveOpen] = useState(false)
  const proc = env.toProc()
  const instantiable = env.merged && !!env.plan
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
      <div style={{ marginBottom: 8 }}>
        <Tooltip title={instantiable ? '按文件里的路线图剧本新建待启动任务（负责人映射＋技能同名重映射）' : '文件里没有 plan_propose 计划事件——无法实例化（仅可离线查看）'}>
          <Button
            size="small"
            icon={<SaveOutlined />}
            disabled={!instantiable}
            onClick={() => setSaveOpen(true)}
            data-testid="offline-process-save-task"
          >
            存为本地任务（待运行）
          </Button>
        </Tooltip>
        <Typography.Text type="secondary" className="tp-note" style={{ marginInlineStart: 8 }}>
          实例化只重建剧本（任务结构＋路线图＋验收）——历史过程不灌库，重跑结果由本地环境决定。
        </Typography.Text>
      </div>
      <TaskProcessView offline={{ proc, events: env.events, generatedAt: env.generatedAt, honestNote: env.honestNote }} title={proc.title} />
      <SaveReplayTaskModal
        env={env}
        open={saveOpen}
        onClose={() => setSaveOpen(false)}
        defaultEngineeringId={defaultEngineeringId}
        onCreated={(t) => {
          onCreated?.(t.id)
        }}
      />
    </Drawer>
  )
}
