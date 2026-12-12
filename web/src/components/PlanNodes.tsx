import { useRef, useState } from 'react'
import { Button, Input, Modal, Select, Tag, Tooltip, Typography } from 'antd'
import { DeleteOutlined, PlusOutlined } from '@ant-design/icons'
import { api } from '../api/client'
import type { Agent, PlanNodeView, Project, StageGate, StagePlan, StageSubtaskSpec, TaskStageGroup } from '../api/types'
import { useUI } from '../store/ui'

/**
 * 分层任务的计划面（REQ-642-c3b2/M450-c3b2，124 号 §5「计划预览卡」「阶段视图」）＋依赖与角色分派
 * （REQ-654-e9bf/M462-e9bf、REQ-656-0daf/M464-0daf，场景方案 §5.1/§5.3）：
 * - 路线图预览卡：确认前可改阶段/门/子任务，可给子任务勾依赖、选负责人（智能体或团队）；
 *   选了团队时提示它带来的执行环境（D8：执行环境随负责人）。
 * - 阶段视图：按计划节点显示落实情况（含未落实、受阻、已跳过），受阻节点可「跳过」或「仍然启动」。
 * 自 EngineeringPage 抽出（三项需求同改工程页——新界面独立成文件）。
 */

/** 计划节点状态的中文标签（pending/blocked/skipped 为计划层状态，其余沿任务状态） */
export const NODE_STATE_LABEL: Record<string, string> = {
  pending: '未落实',
  blocked: '受阻',
  skipped: '已跳过',
  todo: '待开始',
  in_progress: '进行中',
  waiting: '等你',
  done: '已完成',
  cancelled: '已取消',
}

/** 负责人候选：全部智能体（内置标注）＋全部项目（团队）——与「一句话建任务」的候选一致 */
export function assigneeOptions(agents: Agent[], projects: Project[]) {
  return [
    ...agents.map((a) => ({ value: a.id, label: a.is_builtin ? `${a.name}（内置）` : a.name })),
    ...projects.map((p) => ({ value: p.id, label: `团队《${p.name}》` })),
  ]
}

const normDir = (d: string) => d.replace(/\\/g, '/').replace(/\/+$/, '').replace(/^[a-zA-Z]:/, (m) => m.toLowerCase()).trim()

/**
 * 选了团队时的执行环境提示（场景方案 §5.9「要补的一处可见性」）：团队任务用团队成员与绑定目录，
 * 知识默认值取团队归属的工程（124 号 D8）——与父任务的目录不同、或团队没有归属本工程时如实提示。
 */
export function teamEnvHints(p: Project | undefined, engineeringId: string, parentWorkDir: string): { tone: 'warn' | 'info'; text: string }[] {
  if (!p) return []
  const out: { tone: 'warn' | 'info'; text: string }[] = []
  if (p.local_dir) {
    const same = parentWorkDir && normDir(p.local_dir) === normDir(parentWorkDir)
    if (parentWorkDir && !same) {
      out.push({ tone: 'warn', text: `该团队的绑定目录（${p.local_dir}）与父任务的工作目录不同——子任务写团队目录` })
    } else if (!parentWorkDir) {
      out.push({ tone: 'info', text: `子任务写入该团队的绑定目录：${p.local_dir}` })
    }
  } else if (parentWorkDir) {
    out.push({ tone: 'warn', text: '该团队没有绑定目录——父任务的工作目录对团队任务不生效' })
  }
  if ((p.engineering_id ?? '') !== engineeringId) {
    out.push({
      tone: p.engineering_id ? 'warn' : 'info',
      text: p.engineering_id ? '该团队归属其他工程——本工程的知识库/本体方案/记忆对这个子任务不生效' : '该团队未归属任何工程——本工程的知识库/本体方案/记忆对这个子任务不生效',
    })
  }
  return out
}

/** 计划预览卡（124 号 §5「计划预览卡」）：路线图待确认（waiting·decision＋plan.split）时出现；
 *  可改阶段与门、增删阶段、改子任务、勾依赖、选负责人；确认（服务端按计划落实就绪的子任务并启动）／
 *  打回（编排器重出）。testid=task-plan-preview。 */
export function PlanPreviewCard({
  taskId,
  plan,
  agents,
  projects,
  engineeringId,
  parentWorkDir,
  onDone,
}: {
  taskId: string
  plan: StagePlan
  agents: Agent[]
  projects: Project[]
  /** 父任务所属工程（团队环境提示用） */
  engineeringId: string
  /** 父任务的工作目录（空=未填） */
  parentWorkDir: string
  onDone: () => void
}) {
  const { showToast } = useUI()
  // 节点标识：计划里带了就用，没带按服务端缺省规则「s阶段序n序」补上并随修订计划回传——
  // 本地增删行后标识保持稳定，依赖引用不会错位
  const nextId = useRef(0)
  const [stages, setStages] = useState<StageGate[]>(() =>
    JSON.parse(JSON.stringify(plan.stages ?? [])).map((st: StageGate, i: number) => ({
      ...st,
      subtasks: (st.subtasks ?? []).map((sub, j) => ({ ...sub, id: sub.id || `s${i + 1}n${j + 1}` })),
    })),
  )
  const [rejectOpen, setRejectOpen] = useState(false)
  const [rejectText, setRejectText] = useState('')
  const [busy, setBusy] = useState(false)
  const options = assigneeOptions(agents, projects)
  const projectOf = (id?: string) => projects.find((p) => p.id === id)

  const patchStage = (i: number, p: Partial<StageGate>) =>
    setStages((ss) => ss.map((s, j) => (j === i ? { ...s, ...p } : s)))
  const patchSub = (i: number, j: number, p: Partial<StageSubtaskSpec>) =>
    setStages((ss) => ss.map((s, x) => (x === i ? { ...s, subtasks: (s.subtasks ?? []).map((sub, y) => (y === j ? { ...sub, ...p } : sub)) } : s)))
  /** 依赖候选：同阶段靠前的节点＋更早阶段的全部节点（只许向前依赖） */
  const depCandidates = (i: number, j: number) =>
    stages.flatMap((st, x) =>
      x > i ? [] : (st.subtasks ?? []).flatMap((sub, y) => (x === i && y >= j ? [] : [{ value: sub.id as string, label: `${sub.title || '（未命名）'}（${sub.id}）` }])),
    )
  const removeSub = (i: number, j: number) =>
    setStages((ss) => {
      const gone = ss[i]?.subtasks?.[j]?.id
      return ss.map((st, x) => {
        if (x === i) return { ...st, subtasks: (st.subtasks ?? []).filter((_, y) => y !== j) }
        return { ...st, subtasks: (st.subtasks ?? []).map((sub) => (sub.depends_on?.includes(gone as string) ? { ...sub, depends_on: sub.depends_on.filter((d) => d !== gone) } : sub)) }
      })
    })

  const doConfirm = async () => {
    setBusy(true)
    try {
      // 服务端管理的字段不回传（落实回写与跳过标记由服务端维护）
      const clean: StagePlan = {
        ...plan,
        split: true,
        stages: stages.map((st) => ({
          name: st.name,
          gate: st.gate,
          subtasks: (st.subtasks ?? []).map(({ task_id: _t, launched: _l, skipped: _s, ...sub }) => sub),
        })),
      }
      const r = await api.taskPlanConfirm(taskId, clean)
      showToast(`已确认——第 ${r.stage_no} 阶段起 ${r.started} 个子任务已启动`)
      onDone()
    } catch (e: any) {
      showToast(e.message, 'err')
    } finally {
      setBusy(false)
    }
  }
  const doReject = async () => {
    const content = rejectText.trim()
    if (!content) {
      showToast('打回意见不能为空', 'err')
      return
    }
    setRejectOpen(false)
    try {
      await api.taskPlanReject(taskId, content)
      showToast('已打回——编排者将按意见重新出路线图')
      onDone()
    } catch (e: any) {
      showToast(e.message, 'err')
    }
  }
  return (
    <div data-testid="task-plan-preview" className="pn-card">
      <div className="pn-head">
        <Tag color="warning" className="pn-tag">路线图待确认</Tag>
        <Typography.Text type="secondary" className="pn-head-text">可改阶段/门/子任务、勾依赖、选负责人；确认后就绪的子任务按计划启动</Typography.Text>
        <Button size="small" type="primary" loading={busy} onClick={doConfirm} data-testid="task-plan-confirm">确认路线图</Button>
        <Button size="small" onClick={() => { setRejectText(''); setRejectOpen(true) }} data-testid="task-plan-reject">打回</Button>
      </div>
      {stages.map((st, i) => (
        <div key={i} className="pn-stage">
          <div className="pn-stage-row">
            <Tag className="pn-tag">{i + 1}</Tag>
            <Input size="small" value={st.name} onChange={(e) => patchStage(i, { name: e.target.value })} className="pn-stage-name" placeholder={`阶段 ${i + 1} 名称`} data-testid={`task-plan-stage-name-${i + 1}`} />
            <Select size="small" value={st.gate} onChange={(v) => patchStage(i, { gate: v })} className="pn-stage-gate" data-testid={`task-plan-gate-${i + 1}`}
              options={[{ value: 'confirm', label: '逐个确认' }, { value: 'auto', label: '免确认' }]} />
            <Button size="small" type="text" danger icon={<DeleteOutlined />} disabled={stages.length <= 1}
              onClick={() => setStages((ss) => ss.filter((_, j) => j !== i))} data-testid={`task-plan-stage-del-${i + 1}`} />
          </div>
          {(st.subtasks ?? []).map((sub, j) => {
            const team = sub.assignee_id ? projectOf(sub.assignee_id) : undefined
            const hints = team ? teamEnvHints(team, engineeringId, parentWorkDir) : []
            return (
              <div key={sub.id} className="pn-sub" data-testid={`task-plan-sub-${i + 1}-${j + 1}`}>
                <div className="pn-sub-row">
                  <Input size="small" value={sub.title} onChange={(e) => patchSub(i, j, { title: e.target.value })} className="pn-sub-title" placeholder="子任务标题" />
                  <Input size="small" value={sub.goal} onChange={(e) => patchSub(i, j, { goal: e.target.value })} className="pn-sub-goal" placeholder="目标" />
                  <Input size="small" value={(sub.acceptance ?? []).join('；')} className="pn-sub-accept"
                    onChange={(e) => patchSub(i, j, { acceptance: e.target.value.split(/[；;]/).map((x) => x.trim()).filter(Boolean) })} placeholder="验收（分号分隔）" />
                  <Button size="small" type="text" danger icon={<DeleteOutlined />} onClick={() => removeSub(i, j)} />
                </div>
                <div className="pn-sub-meta">
                  <Select size="small" mode="multiple" allowClear className="pn-deps" placeholder="依赖（同阶段或更早阶段的子任务；留空=按阶段顺序）"
                    value={sub.depends_on ?? []} onChange={(v) => patchSub(i, j, { depends_on: v })}
                    options={depCandidates(i, j)} data-testid={`task-plan-deps-${i + 1}-${j + 1}`} />
                  <Select size="small" allowClear showSearch optionFilterProp="label" className="pn-assignee"
                    placeholder="负责人（留空=继承父任务）" value={sub.assignee_id || undefined}
                    onChange={(v) => patchSub(i, j, { assignee_id: v ?? '', assignee_type: v && projects.some((p) => p.id === v) ? 'project' : 'agent' })}
                    options={options} data-testid={`task-plan-assignee-${i + 1}-${j + 1}`} />
                </div>
                {hints.map((h, k) => (
                  <div key={k} className={h.tone === 'warn' ? 'pn-hint warn' : 'pn-hint'}>{h.text}</div>
                ))}
              </div>
            )
          })}
          <Button size="small" type="text" icon={<PlusOutlined />} className="pn-add-sub"
            onClick={() => {
              nextId.current += 1
              patchStage(i, { subtasks: [...(st.subtasks ?? []), { id: `new-${nextId.current}`, title: '', goal: '', acceptance: [] }] })
            }}>
            加子任务
          </Button>
        </div>
      ))}
      <Button size="small" type="dashed" block icon={<PlusOutlined />} className="pn-add-stage"
        disabled={stages.length >= 8}
        onClick={() => setStages((ss) => [...ss, { name: `阶段 ${ss.length + 1}`, gate: 'confirm', subtasks: [] }])}>
        加阶段
      </Button>
      <Modal
        title="打回路线图"
        open={rejectOpen}
        onCancel={() => setRejectOpen(false)}
        onOk={doReject}
        okText="打回"
        cancelText="取消"
      >
        <Input.TextArea autoSize={{ minRows: 3, maxRows: 6 }} placeholder="哪里拆得不合适？编排者会按意见重新出路线图（意见落时间线）"
          value={rejectText} onChange={(e) => setRejectText(e.target.value)} data-testid="task-plan-reject-input" />
      </Modal>
    </div>
  )
}

/** 阶段视图（124 号 §5「父任务详情『阶段』区」）：路线图条（阶段名、门、落实进度）＋各阶段的计划节点
 *  （含未落实、受阻、已跳过；已落实的可点进子任务详情）。testid=task-stages。 */
export function StageStrip({
  plan,
  groups,
  currentStageNo,
  onOpenTask,
  onResolve,
}: {
  plan: StagePlan | null
  groups: TaskStageGroup[]
  currentStageNo: number
  onOpenTask: (id: string) => void
  /** 受阻节点的人工处置（跳过／仍然启动），REQ-654-e9bf */
  onResolve?: (nodeId: string, action: 'skip' | 'launch') => void
}) {
  const nodesOf = (n: number): PlanNodeView[] | undefined => groups.find((x) => x.stage_no === n)?.nodes
  const stat = (n: number) => {
    const nodes = nodesOf(n)
    if (!nodes || nodes.length === 0) return null
    return { total: nodes.length, done: nodes.filter((x) => x.state === 'done' || x.state === 'skipped' || x.state === 'cancelled').length }
  }
  return (
    <div data-testid="task-stages" className="pn-strip">
      <Typography.Text strong className="pn-group-label">阶段</Typography.Text>
      {plan && plan.stages.length > 0 && (
        <div className="pn-stages">
          {plan.stages.map((st, i) => {
            const n = i + 1
            const s = stat(n)
            const prefilled = (st.subtasks ?? []).length > 0
            const label = s ? `${s.done}/${s.total}` : prefilled ? '待启动' : n < currentStageNo ? '已落实' : n === currentStageNo ? '当前' : '待填实'
            const color = s ? (s.done === s.total ? 'success' : 'processing') : n === currentStageNo ? 'warning' : 'default'
            return (
              <Tooltip key={n} title={`阶段 ${n} ${st.name} · ${st.gate === 'auto' ? '免确认' : '逐个确认'} · ${label}`}>
                <Tag color={color} className="pn-tag" data-testid={`task-stage-${n}`}>
                  {n} {st.name}·{st.gate === 'auto' ? '免确认' : '确认'} {label}
                </Tag>
              </Tooltip>
            )
          })}
        </div>
      )}
      {groups.map((g) => {
        const nodes: PlanNodeView[] = g.nodes && g.nodes.length > 0 ? g.nodes : g.tasks.map((c) => ({ id: c.id, stage_no: g.stage_no, index: 0, title: c.title, state: c.status, task: c }))
        if (nodes.length === 0) return null
        return (
          <div key={g.stage_no} className="pn-group">
            <Typography.Text type="secondary" className="pn-group-label">
              阶段 {g.stage_no}{g.name ? ` · ${g.name}` : ''}{g.gate === 'auto' ? ' · 免确认' : ''}
            </Typography.Text>
            {nodes.map((nd) => (
              <div key={nd.id} className="pn-node" data-testid={`task-stage-node-${nd.id}`}>
                <div className="pn-node-row">
                  <Tag className="pn-tag" color={nd.state === 'done' ? 'success' : nd.state === 'in_progress' ? 'processing' : nd.state === 'waiting' || nd.state === 'blocked' ? 'warning' : nd.state === 'pending' ? 'default' : undefined}>
                    {NODE_STATE_LABEL[nd.state] ?? nd.state}{nd.state === 'waiting' && nd.task?.waiting_kind ? `·${WAITING_MIN[nd.task.waiting_kind] ?? nd.task.waiting_kind}` : ''}
                  </Tag>
                  {nd.task ? (
                    <a className="pn-node-link" data-testid={`task-stage-sub-${nd.task.id}`} onClick={() => onOpenTask(nd.task!.id)}>{nd.title}</a>
                  ) : (
                    <span className="pn-node-link">{nd.title}</span>
                  )}
                </div>
                {(nd.deps?.length ?? 0) > 0 && (
                  <div className="pn-node-note">
                    依赖：{(nd.deps ?? []).map((d) => `${d.title}${d.done ? '✓' : `（${NODE_STATE_LABEL[d.state] ?? d.state}）`}`).join('、')}
                  </div>
                )}
                {nd.state === 'pending' && <div className="pn-node-note">{nd.waiting_reason || '就绪，等待启动'}</div>}
                {nd.state === 'blocked' && (
                  <div className="pn-node-actions">
                    <Typography.Text type="warning" className="pn-group-label">受阻：{nd.blocked_reason}</Typography.Text>
                    {onResolve && (
                      <span className="pn-node-btns">
                        <Button size="small" onClick={() => onResolve(nd.id, 'skip')} data-testid={`task-node-skip-${nd.id}`}>跳过</Button>
                        <Button size="small" type="primary" onClick={() => onResolve(nd.id, 'launch')} data-testid={`task-node-launch-${nd.id}`}>仍然启动</Button>
                      </span>
                    )}
                  </div>
                )}
              </div>
            ))}
          </div>
        )
      })}
      {groups.length === 0 && (!plan || plan.stages.length === 0) && (
        <Typography.Text type="secondary" className="pn-empty">尚无阶段——启动后由编排者出路线图。</Typography.Text>
      )}
    </div>
  )
}

const WAITING_MIN: Record<string, string> = {
  question: '等回答',
  approval: '等审批',
  decision: '等裁决',
  deliverable: '待确认交付',
  failed: '运行失败',
}
