import { useEffect, useMemo, useRef, useState } from 'react'
import { Breadcrumb, Button, Drawer, Form, Input, Modal, Segmented, Select, Splitter, Switch, Tag, Tooltip, Typography } from 'antd'
import type { InputRef } from 'antd'
import {
  CheckOutlined,
  DeleteOutlined,
  PlayCircleOutlined,
  PlusOutlined,
  RedoOutlined,
  StopOutlined,
} from '@ant-design/icons'
import { api } from '../api/client'
import { StatusTag, TypeTag } from '../components/templates'
import type { Agent, Engineering, KnowledgeBase, Project, RuntimeProfile, Skill, StageGate, StagePlan, StageSubtaskSpec, Task, TaskDeliverable, TaskDetailResp, TaskStageGroup, TaskStatus, TaskTimelineItem } from '../api/types'
// REQ-590/M431：场景模板单源（seeds/workspace-templates——?raw 编译期内联，沿 REQ-505 单源先例；改 seeds 文件即改向导模板）
import ENG_TEMPLATES_RAW from '../../../seeds/workspace-templates/templates.json?raw'
import { useUI } from '../store/ui'
import { SIDEBAR_WIDTH, sidebarDefaultSize, sidebarRemember } from '../lib/layout'
import { pushRecent } from '../lib/recent' // REQ-616-aa64/M424-aa64 A7（121 号 R3）
import { notifyPending } from '../lib/notify' // REQ-395：任务进「等你」且页面不可见时系统通知（124 号 §4.5）
import Sidebar from '../components/Sidebar'
import ChatWindow from '../components/ChatWindow'
import SaveToNotebookModal from '../components/SaveToNotebookModal'
import EngineeringSidePanel, { type EngineeringPanelView } from '../components/EngineeringSidePanel'

/**
 * 工程专页（REQ-638-cf06/M446-cf06，124 号 §6——工作区模块改造为「工程任务工作台」并更名；
 * 前身 WorkspacePage REQ-549/M356 立页→121 号 R1① 独立模块→本件任务板改造）：
 * 左栏折叠树（工程节点[▦+「N 进行中 · M 等你」徽标]→未完结顶层任务子树）+ 右侧任务板
 * （一句话建任务＋四列看板）或任务详情（任务卡字段栏＋时间线＋评论框＋「展开过程」抽屉）+ 工程侧板。
 * 深链：eino.focus.engineering→本模块（挂载 IIFE 消费+eino:goto.engineering 响应式监听双入口）；
 * eino.focus.task→打开任务详情（项目页徽标/等你入口跳任务）；eino.eng.waiting=1→看板套
 * status=waiting 筛选（GlobalNav「等你」入口写入）。
 * 轮询（124 号 §4.5）：当前工程有进行中任务时 3 秒轮询任务列表，否则静止；任务进「等你」且页面
 * 不可见时发系统通知（复用 notify.ts REQ-395）。
 */
export default function EngineeringPage() {
  const { dataVersion, bumpData, showToast } = useUI()
  const [engineerings, setEngineerings] = useState<Engineering[]>([])
  const [agents, setAgents] = useState<Agent[]>([])
  const [loadErr, setLoadErr] = useState<string | null>(null)
  const [tasks, setTasks] = useState<Task[]>([])
  // 深链：eino.focus.engineering（挂载一次性）+ eino:goto.engineering（常驻挂载响应式）
  const focusEng = (() => {
    try {
      const id = sessionStorage.getItem('eino.focus.engineering') || ''
      if (id) sessionStorage.removeItem('eino.focus.engineering')
      return id
    } catch {
      return ''
    }
  })()
  const [activeEngineeringId, setActiveEngineeringId] = useState<string | null>(focusEng || null)
  const [activeTaskId, setActiveTaskId] = useState<string | null>(null)
  // 看板筛选（status 由「等你」入口/筛选行写入；负责人/搜索为看板工具行）
  const [statusFilter, setStatusFilter] = useState<TaskStatus | null>(() => {
    try {
      if (sessionStorage.getItem('eino.eng.waiting') === '1') {
        sessionStorage.removeItem('eino.eng.waiting')
        return 'waiting'
      }
    } catch { /* 静默 */ }
    return null
  })
  const [assigneeFilter, setAssigneeFilter] = useState<string>('')
  const [kw, setKw] = useState('')
  const [quickFocusTick, setQuickFocusTick] = useState(0) // 左树「＋ 新建任务」→看板输入框聚焦

  useEffect(() => {
    if (focusEng) pushRecent('engineering', focusEng) // A7：挂载聚焦亦入最近记录
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])
  useEffect(() => {
    const gotoEngineering = () => {
      try {
        const id = sessionStorage.getItem('eino.focus.engineering')
        if (id) {
          sessionStorage.removeItem('eino.focus.engineering')
          setActiveEngineeringId(id)
          pushRecent('engineering', id)
        }
        const taskId = sessionStorage.getItem('eino.focus.task')
        if (taskId) sessionStorage.removeItem('eino.focus.task') // 任务深链在 tasks 载入 effect 消费
        if (sessionStorage.getItem('eino.eng.waiting') === '1') {
          sessionStorage.removeItem('eino.eng.waiting')
          setStatusFilter('waiting')
          setActiveTaskId(null) // 等你入口语义＝筛选后的任务板（从任务详情进入同样回看板）
        }
      } catch { /* 静默 */ }
    }
    window.addEventListener('eino:goto.engineering', gotoEngineering)
    window.addEventListener('eino:goto.task', gotoEngineering)
    return () => {
      window.removeEventListener('eino:goto.engineering', gotoEngineering)
      window.removeEventListener('eino:goto.task', gotoEngineering)
    }
  }, [])
  // 任务深链：tasks 载入后按 id 定位（任务不在册=已删，静默忽略）
  const pendingTaskRef = useRef<string | null>(null)
  useEffect(() => {
    try {
      const taskId = sessionStorage.getItem('eino.focus.task')
      if (taskId) {
        sessionStorage.removeItem('eino.focus.task')
        pendingTaskRef.current = taskId
      }
    } catch { /* 静默 */ }
  }, [])
  useEffect(() => {
    const pend = pendingTaskRef.current
    if (!pend || tasks.length === 0) return
    const t = tasks.find((x) => x.id === pend)
    if (t) {
      pendingTaskRef.current = null
      setActiveEngineeringId(t.engineering_id)
      setActiveTaskId(t.id)
    }
  }, [tasks])

  const [createOpen, setCreateOpen] = useState(false)
  // 工程侧板（activity bar 范式；展开态 sessionStorage 持久化——键随模块更名 eino.engineering.panel.open）
  const [sidePanelOpen, setSidePanelOpenState] = useState<boolean>(() => {
    try {
      return sessionStorage.getItem('eino.engineering.panel.open') === '1' || !!focusEng
    } catch {
      return !!focusEng
    }
  })
  const setSidePanelOpen = (o: boolean) => {
    try {
      if (o) sessionStorage.setItem('eino.engineering.panel.open', '1')
      else sessionStorage.removeItem('eino.engineering.panel.open')
    } catch { /* 静默 */ }
    setSidePanelOpenState(o)
  }
  const [panelView, setPanelView] = useState<EngineeringPanelView>('config')

  const [projects, setProjects] = useState<Project[]>([])
  const [skills, setSkills] = useState<Skill[]>([])
  const reload = () => {
    api.listProjects().then(setProjects).catch(() => setProjects([]))
    api.listSkills().then((ss) => setSkills(ss.filter((x) => x.kind !== 'collection'))).catch(() => setSkills([]))
    api.listEngineerings().then((ws) => {
      setEngineerings(ws)
      setLoadErr(null)
      setActiveEngineeringId((cur) => (cur && ws.some((w) => w.id === cur) ? cur : (ws[0]?.id ?? null)))
    }).catch((e) => {
      setEngineerings([])
      setLoadErr(e?.message ?? '工程列表加载失败')
    })
    api.listAgents().then(setAgents).catch(() => setAgents([]))
    api.listTasks().then(setTasks).catch(() => setTasks([]))
  }
  useEffect(reload, [dataVersion])

  // 轮询（124 号 §4.5）：当前工程有进行中任务时 3 秒轮询，否则静止。T7 起轮询走 bumpData——
  // 分层链路（阶段门唤醒编排器/子任务落实/整体确认）全部发生在 detached 运行上，没有用户动作
  // 触发刷新；数据版本一变，看板与打开中的任务详情（含阶段视图）同轮刷新。
  useEffect(() => {
    const hasRunning = tasks.some((t) => t.engineering_id === activeEngineeringId && t.status === 'in_progress')
    if (!hasRunning) return
    const t = setInterval(bumpData, 3000)
    return () => clearInterval(t)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [tasks, activeEngineeringId])

  // 任务进「等你」触达（REQ-395 复用）：新出现的 waiting 且页面不可见 → 系统通知
  const prevWaitingRef = useRef<Set<string>>(new Set())
  useEffect(() => {
    const now = new Set(tasks.filter((t) => t.status === 'waiting').map((t) => t.id))
    for (const t of tasks) {
      if (t.status === 'waiting' && !prevWaitingRef.current.has(t.id)) {
        notifyPending('任务等你', t.title, WAITING_LABEL[t.waiting_kind] || '等待你的处理')
      }
    }
    prevWaitingRef.current = now
  }, [tasks])

  const activeEngineering = engineerings.find((w) => w.id === activeEngineeringId) ?? null
  const activeTask = tasks.find((t) => t.id === activeTaskId) ?? null
  const engTasks = useMemo(
    () => tasks.filter((t) => t.engineering_id === activeEngineeringId),
    [tasks, activeEngineeringId],
  )
  const agentName = (id: string) => agents.find((a) => a.id === id)?.name ?? id

  /** 工程节点 ⚙ → 右侧边栏配置视图（侧边栏若未开则同时打开） */
  const configureEngineering = (engId: string) => {
    setActiveEngineeringId(engId)
    setSidePanelOpen(true)
    setPanelView('config')
  }

  /** 一句话建任务（TaskBoard 快捷建提交）：负责人缺省=工程默认智能体；「问一句」=auto＋建即跑 */
  const quickCreate = async (title: string, opts: { acceptance?: string[]; assigneeId?: string; assigneeType?: 'agent' | 'project'; workDir?: string; auto?: boolean; skillId?: string }) => {
    if (!activeEngineering) {
      showToast('先在左侧选择一个工程，再建任务', 'err')
      return
    }
    try {
      const t = await api.createTask({
        engineering_id: activeEngineering.id,
        title,
        acceptance: opts.acceptance ?? [],
        assignee_id: opts.assigneeId || undefined,
        assignee_type: opts.assigneeType ?? 'agent',
        confirm_mode: opts.auto ? 'auto' : 'manual',
        work_dir: opts.workDir || '',
        skill_id: opts.skillId || undefined,
      })
      bumpData()
      setActiveTaskId(t.id)
      if (opts.auto) launchTask(t.id) // 问一句免确认：建即跑，跑完自动已完成（D5）
      else showToast('任务已创建（待开始）——点「启动」开始执行')
    } catch (e: any) {
      showToast(e.message, 'err')
    }
  }

  /** 任务发起运行（SSE 流——与 runConversation 同契约；终态后刷新看板；「问一句」跑完自动已完成） */
  const launchTask = (taskId: string, onDone?: () => void) => {
    return api.startTask(taskId, {}, (ev) => {
      if (ev.event === 'run.finished' || ev.event === 'run.error') {
        bumpData()
        onDone?.()
      }
    })
  }

  const onEngineeringCreated = (id: string) => {
    setCreateOpen(false)
    reload()
    setActiveEngineeringId(id)
    pushRecent('engineering', id) // A7：新建即入最近记录
    setSidePanelOpen(true)
    setPanelView('config')
    showToast('工程已创建，请在侧边栏设置会话默认值')
  }

  /** 左树「＋ 新建任务」：选工程、回看板并聚焦快捷建输入框 */
  const newTaskIn = (engId: string) => {
    setActiveEngineeringId(engId)
    setActiveTaskId(null)
    setQuickFocusTick((n) => n + 1)
  }

  return (
    <Splitter
      className="main sidebar-splitter"
      onResizeEnd={sidebarRemember}
    >
      <Splitter.Panel defaultSize={sidebarDefaultSize()} min={SIDEBAR_WIDTH.min} max={SIDEBAR_WIDTH.max} className="sidebar-panel">
        <Sidebar
          mode="engineering"
          agents={agents}
          projects={[]}
          engineerings={engineerings}
          tasks={tasks}
          conversations={[]}
          activeAgentId={null}
          activeProjectId={null}
          activeEngineeringId={activeEngineeringId}
          activeTaskId={activeTaskId}
          onSelectAgent={() => {}}
          onSelectProject={() => {}}
          onSelectEngineering={(id) => {
            // 选工程节点＝回任务板（清除任务选中——详情没有独立返回键，树节点即返回入口）
            setActiveTaskId(null)
            setActiveEngineeringId(id)
          }}
          onSelectTask={setActiveTaskId}
          onNewAgent={() => {}}
          onNewProject={() => {}}
          onNewEngineering={() => setCreateOpen(true)}
          onNewConversation={() => {}}
          onNewTask={newTaskIn}
          onConfigureAgent={() => {}}
          onConfigureProject={() => {}}
          onConfigureEngineering={configureEngineering}
          loadErr={loadErr}
          onRetry={reload}
        />
      </Splitter.Panel>
      <Splitter.Panel className="content-panel">
        <div className="proj-content-row">
          <div className="proj-content-main">
            {/* 模块内面包屑（124 号 §4.7）：「工程 › 工程名 › 任务名」 */}
            {activeEngineering && (
              <div style={{ padding: '8px 16px 0' }} data-testid="eng-head">
                <Breadcrumb
                  data-testid="eng-breadcrumb"
                  items={[
                    { title: <Typography.Text style={{ fontSize: 'var(--oa-fs-caption)' }}>▦ 工程</Typography.Text> },
                    {
                      title: (
                        <Typography.Text
                          type="secondary"
                          style={{ fontSize: 'var(--oa-fs-caption)', cursor: activeTask ? 'pointer' : undefined }}
                          onClick={activeTask ? () => setActiveTaskId(null) : undefined}
                        >
                          {activeEngineering.name}
                        </Typography.Text>
                      ),
                    },
                    ...(activeTask
                      ? [{ title: <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>{activeTask.title}</Typography.Text> }]
                      : []),
                  ]}
                />
              </div>
            )}
            {activeTask ? (
              <TaskDetail
                key={activeTask.id}
                taskId={activeTask.id}
                agents={agents}
                engineerings={engineerings}
                projects={projects}
                dataVersion={dataVersion}
                launchTask={launchTask}
                onChanged={() => {
                  bumpData()
                }}
                onDeleted={() => {
                  setActiveTaskId(null)
                  bumpData()
                }}
              />
            ) : (
              <div className="page" style={{ padding: '20px 28px', overflowY: 'auto' }}>
                {activeEngineering ? (
                  <TaskBoard
                    key={activeEngineering.id + quickFocusTick}
                    eng={activeEngineering}
                    tasks={engTasks}
                    agents={agents}
                    projects={projects}
                    agentName={agentName}
                    statusFilter={statusFilter}
                    onStatusFilter={setStatusFilter}
                    assigneeFilter={assigneeFilter}
                    onAssigneeFilter={setAssigneeFilter}
                    kw={kw}
                    onKw={setKw}
                    onOpenTask={setActiveTaskId}
                    onQuickCreate={quickCreate}
                    skills={skills}
                    launchTask={launchTask}
                    onChanged={() => {
                      bumpData()
                    }}
                  />
                ) : (
                  <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-body)' }} data-testid="engineerings-empty-quiet">
                    在左侧选择一个工程开始：一句话建任务→模型执行→进「等你」→确认完成。工程的默认知识库/本体方案会随任务会话自动生效。
                  </Typography.Text>
                )}
              </div>
            )}
          </div>

          {/* 侧板常驻挂载（REQ-237 范式）——竖条随选中工程常驻，open 仅控制展开/收缩 */}
          {activeEngineering && (
            <EngineeringSidePanel
              engineering={activeEngineering}
              agents={agents}
              open={sidePanelOpen}
              view={panelView}
              onViewChange={setPanelView}
              onOpenChange={setSidePanelOpen}
              onChanged={reload}
            />
          )}
        </div>

        {createOpen && <EngineeringModal onClose={() => setCreateOpen(false)} onCreated={onEngineeringCreated} engineerings={engineerings} />}
      </Splitter.Panel>
    </Splitter>
  )
}

const STATUS_LABEL: Record<TaskStatus, string> = {
  todo: '待开始',
  in_progress: '进行中',
  waiting: '等你',
  done: '已完成',
  cancelled: '已取消',
}
const WAITING_LABEL: Record<string, string> = {
  question: '等回答',
  approval: '等审批',
  decision: '等裁决',
  deliverable: '待确认交付',
  failed: '运行失败',
}
/** REQ-646：任务状态 → StatusTag 色调（125 号 §4.4——状态＝色点＋文字，正常态文字不带色）。 */
const STATUS_TONE: Record<TaskStatus, 'ok' | 'warn' | 'danger' | 'run' | 'idle'> = {
  todo: 'idle',
  in_progress: 'run',
  waiting: 'warn',
  done: 'ok',
  cancelled: 'idle',
}
const RUN_REASON_LABEL: Record<string, string> = {
  completed: '✓ 运行完成',
  interrupted: '⏸ 已挂起 · 等待答复',
  stopped: '⏹ 已停止',
  paused: '⏸ 安全点暂停',
  verify_failed: '⚠ 运行结束但验证未通过',
  max_iterations: '◈ 已达最大步数上限（已收尾）',
  error: '⚠ 运行失败',
}

/** 交付卡（REQ-639-9ff3/M447-9ff3，124 号 §4.4）：摘要＋产物（存笔记本）＋未完成/未验证＋
 *  structured=false 兜底如实标注＋动作（确认完成/打回——仅等你·待确认交付）。 */
function DeliverableCard({
  d,
  engineering,
  taskWaiting,
  onConfirm,
  onReject,
}: {
  d: TaskDeliverable
  engineering?: Engineering | null
  taskWaiting: boolean
  onConfirm: () => void
  onReject: () => void
}) {
  const [saveTarget, setSaveTarget] = useState<{ name: string; path?: string; size?: number; file_id?: string } | null>(null)
  return (
    <div data-testid={`task-deliverable-${d.run_id.slice(0, 8)}`} style={{ background: 'var(--oa-bg-subtle)', borderRadius: 8, padding: '8px 10px' }}>
      <div style={{ display: 'flex', alignItems: 'center', gap: 6, marginBottom: 4 }}>
        <Tag color="processing" style={{ margin: 0, fontSize: 'var(--oa-fs-caption)' }}>交付</Tag>
        {d.mark && <Tag color="warning" style={{ margin: 0, fontSize: 'var(--oa-fs-caption)' }}>{d.mark === 'verify_failed' ? '验证未通过' : '迭代上限收尾'}</Tag>}
        {!d.structured && <Tag style={{ margin: 0, fontSize: 'var(--oa-fs-caption)' }}>非结构化（按正文兜底）</Tag>}
        <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)', marginLeft: 'auto' }}>run {d.run_id.slice(0, 8)}</Typography.Text>
      </div>
      <Typography.Paragraph style={{ fontSize: 'var(--oa-fs-caption)', marginBottom: 6, whiteSpace: 'pre-wrap' }}>{d.summary || '（无正文）'}</Typography.Paragraph>
      {(d.artifacts ?? []).length > 0 && (
        <div style={{ marginBottom: 6 }}>
          <Typography.Text strong style={{ fontSize: 'var(--oa-fs-caption)' }}>产物（{d.artifacts.length}）</Typography.Text>
          <ul style={{ margin: '4px 0 0', paddingLeft: 18, fontSize: 'var(--oa-fs-caption)', lineHeight: 1.9 }}>
            {d.artifacts.map((a, i) => (
              <li key={a.file_id + a.name + i}>
                {a.name}
                {a.file_id && engineering && (
                  <Button size="small" type="link" style={{ padding: '0 4px', fontSize: 'var(--oa-fs-caption)' }} data-testid={`deliverable-save-${i}`} onClick={() => setSaveTarget({ name: a.name, path: a.path, file_id: a.file_id })}>
                    存笔记本
                  </Button>
                )}
              </li>
            ))}
          </ul>
        </div>
      )}
      {(d.unfinished ?? []).length > 0 && (
        <div style={{ marginBottom: 6 }}>
          <Typography.Text strong style={{ fontSize: 'var(--oa-fs-caption)' }}>未完成（{d.unfinished.length}）</Typography.Text>
          <ul style={{ margin: '4px 0 0', paddingLeft: 18, fontSize: 'var(--oa-fs-caption)', lineHeight: 1.8 }}>
            {d.unfinished.map((u, i) => <li key={i}>{u}</li>)}
          </ul>
        </div>
      )}
      <div style={{ fontSize: 'var(--oa-fs-caption)', color: 'var(--oa-fg-3)' }}>
        {(d.unverified ?? []).length > 0 ? `未验证：${d.unverified.join('；')}` : '未验证项：模型未申报'}
      </div>
      {taskWaiting && (
        <div style={{ display: 'flex', gap: 6, marginTop: 8 }}>
          <Button size="small" type="primary" icon={<CheckOutlined />} data-testid="deliverable-confirm" onClick={onConfirm}>确认完成</Button>
          <Button size="small" icon={<RedoOutlined />} data-testid="deliverable-reject" onClick={onReject}>打回</Button>
        </div>
      )}
      {saveTarget && engineering && (
        <SaveToNotebookModal
          engineering={engineering}
          file={saveTarget}
          onClose={() => setSaveTarget(null)}
        />
      )}
    </div>
  )
}

/** 任务卡（看板列内）：标题/目标摘要/等待子类 Tag/负责人＋按状态的最小动作集（124 号 §6）。
 *  看板不引入拖拽（D12）——状态只由动作与运行联动改变。 */
function TaskCard({
  task,
  agentName,
  projectName,
  onOpen,
  onLaunch,
  onStop,
  onCancel,
  onDelete,
}: {
  task: Task
  agentName: (id: string) => string
  projectName: (id: string) => string
  onOpen: () => void
  onLaunch: () => void
  onStop: () => void
  onCancel: () => void
  onDelete: () => void
}) {
  const open = ['todo', 'in_progress', 'waiting'].includes(task.status)
  return (
    <div
      data-testid={`task-card-${task.id}`}
      role="button"
      tabIndex={0}
      onClick={onOpen}
      onKeyDown={(e) => { if (e.key === 'Enter') onOpen() }}
      style={{ border: '1px solid var(--oa-line)', borderRadius: 10, padding: '8px 10px', cursor: 'pointer', background: 'var(--oa-bg-surface)' }}
    >
      <div style={{ display: 'flex', alignItems: 'center', gap: 6, minWidth: 0 }}>
        <span style={{ fontWeight: 600, fontSize: 'var(--oa-fs-body)', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', flex: 1 }} title={task.title}>
          {task.title}
        </span>
        {task.parent_id && <TypeTag>子任务·阶段 {task.stage_no}</TypeTag>}
        {!task.parent_id && task.plan?.split && <TypeTag>
          <span data-testid={`task-plan-tag-${task.id}`}>{task.plan.stages.length} 阶段</span>
        </TypeTag>}
        {task.confirm_mode === 'auto' && <TypeTag>问一句</TypeTag>}
        {task.status === 'waiting' && task.waiting_kind && (
          <span data-testid={`task-waiting-${task.id}`}><StatusTag tone="warn">{WAITING_LABEL[task.waiting_kind]}</StatusTag></span>
        )}
      </div>
      {task.description && (
        <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)', display: 'block', marginTop: 2 }} ellipsis>
          {task.description}
        </Typography.Text>
      )}
      <div style={{ display: 'flex', alignItems: 'center', gap: 4, marginTop: 6 }} onClick={(e) => e.stopPropagation()}>
        <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)', marginRight: 'auto' }}>
          {task.assignee_type === 'agent' ? `@ ${agentName(task.assignee_id)}` : `团队《${projectName(task.assignee_id)}》`}
        </Typography.Text>
        <StatusTag tone={STATUS_TONE[task.status]}>{STATUS_LABEL[task.status]}</StatusTag>
        {task.status === 'todo' && (
          <>
            <Button size="small" type="text" icon={<PlayCircleOutlined />} aria-label={`启动 ${task.title}`} data-testid={`task-start-${task.id}`} onClick={onLaunch}>启动</Button>
            <Button size="small" type="text" aria-label={`取消 ${task.title}`} onClick={onCancel}>取消</Button>
          </>
        )}
        {task.status === 'in_progress' && (
          <Button size="small" type="text" icon={<StopOutlined />} aria-label={`停止 ${task.title}`} data-testid={`task-stop-${task.id}`} onClick={onStop}>停止</Button>
        )}
        {task.status === 'waiting' && task.waiting_kind === 'failed' && (
          <>
            <Button size="small" type="text" icon={<RedoOutlined />} aria-label={`重试 ${task.title}`} data-testid={`task-retry-${task.id}`} onClick={onLaunch}>重试</Button>
            <Button size="small" type="text" aria-label={`取消 ${task.title}`} onClick={onCancel}>取消</Button>
          </>
        )}
        {!open && (
          <Button size="small" type="text" danger icon={<DeleteOutlined />} aria-label={`删除 ${task.title}`} onClick={onDelete} />
        )}
      </div>
    </div>
  )
}

/** 任务板（右窗·未选中任务，124 号 §6）：顶部一句话建任务（可展开补验收/负责人/目录，可切「问一句」）
 *  ＋筛选行＋看板四列（待开始/进行中/等你/已完成；只放顶层任务——T7 子任务不占卡）。 */
function TaskBoard({
  eng,
  tasks,
  agents,
  projects,
  agentName,
  statusFilter,
  onStatusFilter,
  assigneeFilter,
  onAssigneeFilter,
  kw,
  onKw,
  onOpenTask,
  onQuickCreate,
  launchTask,
  onChanged,
  skills,
}: {
  eng: Engineering
  tasks: Task[]
  agents: Agent[]
  /** 团队负责人候选（REQ-640：负责人可选项目——跨工程全部项目可选） */
  projects: Project[]
  agentName: (id: string) => string
  statusFilter: TaskStatus | null
  onStatusFilter: (s: TaskStatus | null) => void
  assigneeFilter: string
  onAssigneeFilter: (id: string) => void
  kw: string
  onKw: (v: string) => void
  onOpenTask: (id: string) => void
  onQuickCreate: (title: string, opts: { acceptance?: string[]; assigneeId?: string; assigneeType?: 'agent' | 'project'; workDir?: string; auto?: boolean; skillId?: string }) => void
  launchTask: (taskId: string, onDone?: () => void) => { abort: () => void; done: Promise<void> }
  onChanged: () => void
  /** 工作流技能候选（REQ-643 T8：任务级手动指定编排参照——普通技能，集合除外） */
  skills?: Skill[]
}) {
  const { showToast } = useUI()
  const [title, setTitle] = useState('')
  const [expanded, setExpanded] = useState(false)
  const [auto, setAuto] = useState(false)
  const [acceptanceText, setAcceptanceText] = useState('')
  const [assigneeId, setAssigneeId] = useState('')
  const [assigneeType, setAssigneeType] = useState<'agent' | 'project'>('agent')
  const [workDir, setWorkDir] = useState('')
  const [skillId, setSkillId] = useState('')
  const [creating, setCreating] = useState(false)
  const inputRef = useRef<InputRef>(null)
  useEffect(() => {
    inputRef.current?.focus() // 快捷建聚焦（quickFocusTick 变化经 key 重建触发）
  }, [])

  const submit = async () => {
    const t = title.trim()
    if (!t) return
    setCreating(true)
    try {
      await onQuickCreate(t, {
        acceptance: acceptanceText.split('\n').map((s) => s.trim()).filter(Boolean),
        assigneeId,
        assigneeType,
        workDir,
        auto,
        skillId,
      })
      setTitle('')
      setAcceptanceText('')
      setWorkDir('')
      setAssigneeId('')
      setSkillId('')
      setExpanded(false)
    } finally {
      setCreating(false)
    }
  }

  const doStop = async (task: Task) => {
    try {
      await api.stopTask(task.id)
      onChanged()
    } catch (e: any) {
      showToast(e.message, 'err')
    }
  }
  const doCancel = (task: Task) => {
    Modal.confirm({
      title: `取消任务「${task.title}」？`,
      content: '取消后不再执行（活跃运行会先停止）；已取消的任务不可再启动。',
      okText: '取消任务',
      okButtonProps: { danger: true },
      cancelText: '暂不',
      onOk: async () => {
        try {
          await api.cancelTask(task.id)
          onChanged()
        } catch (e: any) {
          showToast(e.message, 'err')
        }
      },
    })
  }
  const doDelete = (task: Task) => {
    Modal.confirm({
      title: `删除任务「${task.title}」？`,
      content: '删除后评论与状态记录一并删除；绑定会话保留（解绑后可从会话列表找到）。',
      okText: '删除',
      okButtonProps: { danger: true },
      cancelText: '取消',
      onOk: async () => {
        try {
          await api.deleteTask(task.id)
          onChanged()
        } catch (e: any) {
          showToast(e.message, 'err')
        }
      },
    })
  }

  const projectName = (id: string) => projects.find((p) => p.id === id)?.name ?? id
  const kwTrim = kw.trim().toLowerCase()
  const visible = tasks.filter((t) => {
    if (t.status === 'cancelled') return false // 已取消不占看板列（详情可查证）
    if (statusFilter && t.status !== statusFilter) return false
    if (assigneeFilter && t.assignee_id !== assigneeFilter) return false
    if (kwTrim && !(t.title.toLowerCase().includes(kwTrim) || t.description.toLowerCase().includes(kwTrim))) return false
    return true
  })
  const columns: { key: TaskStatus; label: string }[] = [
    { key: 'todo', label: '待开始' },
    { key: 'in_progress', label: '进行中' },
    { key: 'waiting', label: '等你' },
    { key: 'done', label: '已完成' },
  ]

  return (
    <div data-testid="eng-board">
      <Typography.Title level={5} style={{ marginTop: 0, marginBottom: 4 }}>
        ▦ 工程：{eng.name}
      </Typography.Title>
      {eng.description && (
        <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)', display: 'block', marginBottom: 8 }}>
          {eng.description}
        </Typography.Text>
      )}
      {/* 一句话建任务（TaskQuickCreate）：折叠=标题一行；展开=验收（每行一条）/负责人/工作目录＋「问一句」 */}
      <div style={{ border: '1px dashed var(--oa-line)', borderRadius: 10, padding: '8px 10px', marginBottom: 12 }} data-testid="eng-task-quick">
        <div style={{ display: 'flex', gap: 8 }}>
          <Input
            ref={inputRef}
            size="small"
            placeholder="一句话建任务：要让谁做什么？（回车创建）"
            value={title}
            onChange={(e) => setTitle(e.target.value)}
            onPressEnter={submit}
            data-testid="eng-task-quick-input"
          />
          <Button size="small" type="primary" loading={creating} disabled={!title.trim()} onClick={submit}>建任务</Button>
          <Button size="small" type="text" onClick={() => setExpanded((v) => !v)}>{expanded ? '收起' : '补详情'}</Button>
        </div>
        {expanded && (
          <div style={{ marginTop: 8, display: 'flex', flexDirection: 'column', gap: 6 }}>
            <Input.TextArea
              size="small"
              placeholder="验收标准（每行一条，可选）"
              autoSize={{ minRows: 2, maxRows: 4 }}
              value={acceptanceText}
              onChange={(e) => setAcceptanceText(e.target.value)}
              data-testid="eng-task-quick-acceptance"
            />
            <Select
              size="small"
              style={{ minWidth: 260 }}
              allowClear
              showSearch
              optionFilterProp="label"
              placeholder="工作流技能（可选——编排器出路线图的参照；不选则按描述自行匹配）"
              value={skillId || undefined}
              onChange={(v) => setSkillId(v ?? '')}
              options={(skills ?? []).map((sk) => ({ value: sk.id, label: sk.name, title: sk.description }))}
              data-testid="eng-task-quick-skill"
            />
            <div style={{ display: 'flex', gap: 8, alignItems: 'center' }}>
              <Select
                size="small"
                style={{ minWidth: 180 }}
                allowClear
                placeholder="负责人（缺省=工程默认智能体）"
                value={assigneeId || undefined}
                onChange={(v) => {
                  setAssigneeId(v ?? '')
                  // 选中的是项目 → 负责人类型=团队（REQ-640：执行环境来自该项目，D8）
                  setAssigneeType(projects.some((p) => p.id === v) ? 'project' : 'agent')
                }}
                options={[
                  ...agents.map((a) => ({ value: a.id, label: a.is_builtin ? `${a.name}（内置）` : a.name })),
                  // REQ-640：负责人=项目（团队）——跨工程全部项目可选；执行环境来自该项目（D8）
                  ...projects.map((p) => ({ value: p.id, label: `团队《${p.name}》` })),
                ]}
                data-testid="eng-task-quick-assignee"
              />
              <Input
                size="small"
                style={{ flex: 1 }}
                placeholder="工作目录（可选，绝对路径；~ 自动展开）"
                value={workDir}
                onChange={(e) => setWorkDir(e.target.value)}
                data-testid="eng-task-quick-workdir"
              />
              <Tooltip title="「问一句」：免确认任务——跑完自动已完成，不等交付确认（快问快答用）">
                <span style={{ fontSize: 'var(--oa-fs-caption)', whiteSpace: 'nowrap' }}>
                  <Switch size="small" checked={auto} onChange={setAuto} data-testid="eng-task-quick-auto" /> 问一句
                </span>
              </Tooltip>
            </div>
          </div>
        )}
      </div>

      {/* 筛选行：等你入口落地（status 筛选）＋负责人＋搜索（REQ-587 语义改为任务搜索） */}
      <div style={{ display: 'flex', gap: 8, alignItems: 'center', marginBottom: 10 }}>
        <Segmented
          size="small"
          value={statusFilter ?? 'all'}
          onChange={(v) => onStatusFilter(v === 'all' ? null : (v as TaskStatus))}
          options={[
            { value: 'all', label: '全部' },
            ...columns.map((c) => ({ value: c.key, label: c.label })),
          ]}
          data-testid="eng-board-status"
        />
        <Select
          size="small"
          style={{ minWidth: 140 }}
          allowClear
          placeholder="负责人"
          value={assigneeFilter || undefined}
          onChange={(v) => onAssigneeFilter(v ?? '')}
          options={agents.map((a) => ({ value: a.id, label: a.name }))}
        />
        <Input
          size="small"
          style={{ maxWidth: 220 }}
          allowClear
          placeholder="搜索任务（标题/目标）"
          value={kw}
          onChange={(e) => onKw(e.target.value)}
          data-testid="eng-board-search"
        />
      </div>

      {/* 看板四列 */}
      <div style={{ display: 'grid', gridTemplateColumns: 'repeat(4, minmax(220px, 1fr))', gap: 10, alignItems: 'start' }}>
        {columns.map((col) => {
          const list = visible.filter((t) => t.status === col.key)
          return (
            <div key={col.key} data-testid={`eng-col-${col.key}`} style={{ background: 'var(--oa-bg-subtle)', borderRadius: 10, padding: 8, minHeight: 120 }}>
              <div style={{ fontSize: 'var(--oa-fs-caption)', fontWeight: 600, marginBottom: 8 }}>
                {col.label} <span style={{ color: 'var(--oa-fg-3)', fontWeight: 400 }}>{list.length}</span>
              </div>
              {list.length === 0 ? (
                <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>{col.key === 'todo' ? '一句话建任务开始' : '暂无'}</Typography.Text>
              ) : (
                <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
                  {list.map((t) => (
                    <TaskCard
                      key={t.id}
                      task={t}
                      agentName={agentName}
                      projectName={projectName}
                      onOpen={() => onOpenTask(t.id)}
                      onLaunch={() => launchTask(t.id)}
                      onStop={() => doStop(t)}
                      onCancel={() => doCancel(t)}
                      onDelete={() => doDelete(t)}
                    />
                  ))}
                </div>
              )}
            </div>
          )
        })}
      </div>
    </div>
  )
}

/** 计划预览卡（REQ-642-c3b2/M450-c3b2，124 号 §5「计划预览卡（T7）」）：时间线顶部——路线图待确认
 *  （waiting·decision＋plan.split）时出现；可改阶段与门、增删阶段、改子任务；确认（服务端按计划
 *  落实第一阶段并启动，不再经模型）／打回（编排器重出）。testid=task-plan-preview。 */
function PlanPreviewCard({
  taskId,
  plan,
  onDone,
}: {
  taskId: string
  plan: StagePlan
  onDone: () => void
}) {
  const { showToast } = useUI()
  const [stages, setStages] = useState<StageGate[]>(() => JSON.parse(JSON.stringify(plan.stages ?? [])))
  const [rejectOpen, setRejectOpen] = useState(false)
  const [rejectText, setRejectText] = useState('')
  const [busy, setBusy] = useState(false)
  const patchStage = (i: number, p: Partial<StageGate>) =>
    setStages((ss) => ss.map((s, j) => (j === i ? { ...s, ...p } : s)))
  const patchSub = (i: number, j: number, p: Partial<StageSubtaskSpec>) =>
    setStages((ss) => ss.map((s, x) => (x === i ? { ...s, subtasks: (s.subtasks ?? []).map((sub, y) => (y === j ? { ...sub, ...p } : sub)) } : s)))
  const doConfirm = async () => {
    setBusy(true)
    try {
      const revised: StagePlan = { ...plan, split: true, stages }
      const r = await api.taskPlanConfirm(taskId, revised)
      showToast(`已确认——第 ${r.stage_no} 阶段 ${r.started} 个子任务已启动`)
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
    <div data-testid="task-plan-preview" style={{ border: '1px solid var(--oa-line)', borderRadius: 8, padding: '8px 10px', background: 'var(--oa-bg-subtle)' }}>
      <div style={{ display: 'flex', alignItems: 'center', gap: 6, marginBottom: 6 }}>
        <Tag color="warning" style={{ margin: 0, fontSize: 'var(--oa-fs-caption)' }}>路线图待确认</Tag>
        <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)', flex: 1 }}>可直接修改阶段/门/子任务，确认后按此计划落实第一阶段并启动</Typography.Text>
        <Button size="small" type="primary" loading={busy} onClick={doConfirm} data-testid="task-plan-confirm">确认路线图</Button>
        <Button size="small" onClick={() => { setRejectText(''); setRejectOpen(true) }} data-testid="task-plan-reject">打回</Button>
      </div>
      {stages.map((st, i) => (
        <div key={i} style={{ borderTop: i > 0 ? '1px dashed var(--oa-line)' : undefined, padding: '6px 0' }}>
          <div style={{ display: 'flex', gap: 4, alignItems: 'center' }}>
            <Tag style={{ margin: 0, fontSize: 'var(--oa-fs-caption)' }}>{i + 1}</Tag>
            <Input size="small" value={st.name} onChange={(e) => patchStage(i, { name: e.target.value })} style={{ width: 180 }} placeholder={`阶段 ${i + 1} 名称`} data-testid={`task-plan-stage-name-${i + 1}`} />
            <Select size="small" value={st.gate} onChange={(v) => patchStage(i, { gate: v })} style={{ width: 110 }} data-testid={`task-plan-gate-${i + 1}`}
              options={[{ value: 'confirm', label: '逐个确认' }, { value: 'auto', label: '免确认' }]} />
            <Button size="small" type="text" danger icon={<DeleteOutlined />} disabled={stages.length <= 1}
              onClick={() => setStages((ss) => ss.filter((_, j) => j !== i))} data-testid={`task-plan-stage-del-${i + 1}`} />
          </div>
          {(st.subtasks ?? []).map((sub, j) => (
            <div key={j} style={{ display: 'flex', gap: 4, alignItems: 'center', marginTop: 4, paddingLeft: 24 }}>
              <Input size="small" value={sub.title} onChange={(e) => patchSub(i, j, { title: e.target.value })} style={{ width: 150 }} placeholder="子任务标题" />
              <Input size="small" value={sub.goal} onChange={(e) => patchSub(i, j, { goal: e.target.value })} style={{ flex: 1 }} placeholder="目标" />
              <Input size="small" value={(sub.acceptance ?? []).join('；')} style={{ width: 170 }}
                onChange={(e) => patchSub(i, j, { acceptance: e.target.value.split(/[；;]/).map((x) => x.trim()).filter(Boolean) })} placeholder="验收（分号分隔）" />
              <Button size="small" type="text" danger icon={<DeleteOutlined />}
                onClick={() => setStages((ss) => ss.map((s, x) => (x === i ? { ...s, subtasks: (s.subtasks ?? []).filter((_, y) => y !== j) } : s)))} />
            </div>
          ))}
          <Button size="small" type="text" icon={<PlusOutlined />} style={{ marginTop: 2, marginLeft: 24, fontSize: 'var(--oa-fs-caption)' }}
            onClick={() => patchStage(i, { subtasks: [...(st.subtasks ?? []), { title: '', goal: '', acceptance: [] }] })}>
            加子任务
          </Button>
        </div>
      ))}
      <Button size="small" type="dashed" block icon={<PlusOutlined />} style={{ marginTop: 4 }}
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

/** 阶段视图（REQ-642-c3b2/M450-c3b2，124 号 §5「父任务详情『阶段』区（T7）」）：路线图条（阶段名、
 *  门、落实状态）＋各阶段子任务卡（点开进子任务详情——复用任务详情）。testid=task-stages。 */
function StageStrip({
  plan,
  groups,
  currentStageNo,
  onOpenTask,
}: {
  plan: StagePlan | null
  groups: TaskStageGroup[]
  currentStageNo: number
  onOpenTask: (id: string) => void
}) {
  const stat = (n: number) => {
    const g = groups.find((x) => x.stage_no === n)
    if (!g || g.tasks.length === 0) return null
    return { total: g.tasks.length, done: g.tasks.filter((t) => t.status === 'done').length }
  }
  return (
    <div data-testid="task-stages" style={{ borderTop: '1px solid var(--oa-line)', paddingTop: 6 }}>
      <Typography.Text strong style={{ fontSize: 'var(--oa-fs-caption)' }}>阶段</Typography.Text>
      {plan && plan.stages.length > 0 && (
        <div style={{ display: 'flex', gap: 4, flexWrap: 'wrap', marginTop: 4 }}>
          {plan.stages.map((st, i) => {
            const n = i + 1
            const s = stat(n)
            const label = s ? `${s.done}/${s.total}` : n < currentStageNo ? '已落实' : n === currentStageNo ? '当前' : '未落实'
            const color = s ? (s.done === s.total ? 'success' : 'processing') : n === currentStageNo ? 'warning' : 'default'
            return (
              <Tooltip key={n} title={`阶段 ${n} ${st.name} · ${st.gate === 'auto' ? '免确认' : '逐个确认'} · ${label}`}>
                <Tag color={color} style={{ margin: 0, fontSize: 'var(--oa-fs-caption)' }} data-testid={`task-stage-${n}`}>
                  {n} {st.name}·{st.gate === 'auto' ? '免确认' : '确认'} {label}
                </Tag>
              </Tooltip>
            )
          })}
        </div>
      )}
      {groups.filter((g) => g.tasks.length > 0).map((g) => (
        <div key={g.stage_no} style={{ marginTop: 6 }}>
          <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>
            阶段 {g.stage_no}{g.name ? ` · ${g.name}` : ''}{g.gate === 'auto' ? ' · 免确认' : ''}
          </Typography.Text>
          {g.tasks.map((c) => (
            <div key={c.id} style={{ display: 'flex', alignItems: 'center', gap: 6, marginTop: 2 }}>
              <Tag style={{ margin: 0, fontSize: 'var(--oa-fs-caption)' }} color={c.status === 'done' ? 'success' : c.status === 'in_progress' ? 'processing' : c.status === 'waiting' ? 'warning' : 'default'}>
                {STATUS_LABEL[c.status]}{c.status === 'waiting' && c.waiting_kind ? `·${WAITING_LABEL[c.waiting_kind]}` : ''}
              </Tag>
              <a style={{ fontSize: 'var(--oa-fs-caption)' }} data-testid={`task-stage-sub-${c.id}`} onClick={() => onOpenTask(c.id)}>{c.title}</a>
            </div>
          ))}
        </div>
      ))}
      {groups.length === 0 && (!plan || plan.stages.length === 0) && (
        <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)', display: 'block', marginTop: 4 }}>尚无阶段——启动后由编排者出路线图。</Typography.Text>
      )}
    </div>
  )
}

/** 任务详情（右窗·选中任务，124 号 §6）：左任务卡字段栏（目标/验收/负责人/上下文回执）＋右时间线
 *  ＋底部评论框（「触发运行」开关）＋「展开过程」抽屉（绑定会话 ChatWindow——可看可插话，
 *  挂起答复/审批卡复用其内建能力；REQ-582 起的「配了看不出」由上下文回执承接呈现）。
 *  T7：父任务挂路线图预览卡（待确认时）＋阶段视图；子任务详情复用本组件，带「返回父任务」。 */
function TaskDetail({
  taskId,
  agents,
  engineerings,
  projects,
  dataVersion,
  launchTask,
  onChanged,
  onDeleted,
  parentTaskId,
  onBackParent,
}: {
  taskId: string
  agents: Agent[]
  engineerings: Engineering[]
  projects: Project[]
  /** 页面数据版本（任务详情启动运行后状态由钩子异步回执——bumpData 即随轮刷新，不等用户动作） */
  dataVersion: number
  launchTask: (taskId: string, onDone?: () => void) => { abort: () => void; done: Promise<void> }
  onChanged: () => void
  onDeleted: () => void
  /** T7 子任务视图：父任务 id 与返回回调（子任务详情复用任务详情，124 号 §5） */
  parentTaskId?: string
  onBackParent?: () => void
}) {
  const { showToast } = useUI()
  const [detail, setDetail] = useState<TaskDetailResp | null>(null)
  const [timeline, setTimeline] = useState<TaskTimelineItem[]>([])
  const [comment, setComment] = useState('')
  const [trigger, setTrigger] = useState(false)
  const [sending, setSending] = useState(false)
  const [drawerOpen, setDrawerOpen] = useState(false)
  const [rejectOpen, setRejectOpen] = useState(false)
  const [rejectText, setRejectText] = useState('')
  // T7 分层面：子任务按阶段分组＋子任务详情内嵌导航（复用任务详情）
  const [stageGroups, setStageGroups] = useState<TaskStageGroup[]>([])
  const [subTaskId, setSubTaskId] = useState<string | null>(null)
  // T8 沉淀面：整体确认后可把走通的编排沉淀为工作流技能草稿（确认后入库）
  const [draft, setDraft] = useState<{ name: string; description: string; instruction: string } | null>(null)
  const [distilling, setDistilling] = useState(false)
  const agentName = (id: string) => agents.find((a) => a.id === id)?.name ?? id
  const projectName = (id: string) => projects.find((p) => p.id === id)?.name ?? id

  const load = () => {
    api.getTask(taskId).then(setDetail).catch((e) => showToast(e.message, 'err'))
    api.taskTimeline(taskId).then((r) => setTimeline(r.items ?? [])).catch(() => setTimeline([]))
    api.taskChildren(taskId).then((r) => setStageGroups(r.groups ?? [])).catch(() => setStageGroups([]))
  }
  useEffect(load, [taskId, dataVersion])
  // 切换任务主体时重置子详情导航
  useEffect(() => setSubTaskId(null), [taskId])
  const refresh = () => {
    load()
    onChanged()
  }

  const doAction = async (fn: () => Promise<unknown>, okMsg?: string) => {
    try {
      await fn()
      if (okMsg) showToast(okMsg)
      refresh()
    } catch (e: any) {
      showToast(e.message, 'err')
    }
  }
  const sendComment = async () => {
    const content = comment.trim()
    if (!content) return
    const running = detail?.status === 'in_progress'
    setSending(true)
    try {
      if (trigger && running) {
        // 运行中触发＝插话（steer，轮界接续）——JSON 通道（202）
        await api.commentTask(taskId, content, true)
        showToast('已受理插话——将在安全点生效')
      } else if (trigger) {
        // 无活跃运行触发＝发起新运行（SSE）；终态后刷新
        api.commentTaskStream(taskId, content, (ev) => {
          if (ev.event === 'run.finished' || ev.event === 'run.error') refresh()
        })
        showToast('已触发运行')
      } else {
        await api.commentTask(taskId, content, false)
      }
      setComment('')
      refresh()
    } catch (e: any) {
      showToast(e.message, 'err')
    } finally {
      setSending(false)
    }
  }

  if (!detail) {
    return <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-body)', padding: 24 }}>加载中…</Typography.Text>
  }
  const t = detail
  const open = ['todo', 'in_progress', 'waiting'].includes(t.status)
  const engName = engineerings.find((w) => w.id === t.engineering_id)?.name ?? t.engineering_id
  // T7：选中子任务→内嵌渲染子任务详情（复用任务详情，带返回父任务）
  if (subTaskId) {
    return (
      <TaskDetail
        taskId={subTaskId}
        agents={agents}
        engineerings={engineerings}
        projects={projects}
        dataVersion={dataVersion}
        launchTask={launchTask}
        onChanged={onChanged}
        onDeleted={() => { setSubTaskId(null); onChanged() }}
        parentTaskId={taskId}
        onBackParent={() => setSubTaskId(null)}
      />
    )
  }
  return (
    <div style={{ display: 'flex', flexDirection: 'column', height: '100%', minHeight: 0 }} data-testid="task-detail">
      <div style={{ display: 'flex', gap: 16, padding: '12px 20px', flex: 1, minHeight: 0 }}>
        {/* 左：任务卡字段栏（T7：父任务在字段栏下挂阶段视图——路线图条＋子任务卡） */}
        <div style={{ width: 320, flex: 'none', display: 'flex', flexDirection: 'column', gap: 8, overflowY: 'auto' }}>
          <div style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
            {parentTaskId && (
              <Button size="small" type="link" style={{ padding: 0, fontSize: 'var(--oa-fs-caption)' }} onClick={onBackParent} data-testid="task-back-parent">
                ← 返回父任务
              </Button>
            )}
            <Typography.Title level={5} style={{ margin: 0, flex: 1 }}>{t.title}</Typography.Title>
            <span data-testid="task-status-tag"><StatusTag tone={STATUS_TONE[t.status]}>{STATUS_LABEL[t.status]}{t.status === 'waiting' && t.waiting_kind ? `·${WAITING_LABEL[t.waiting_kind]}` : ''}</StatusTag></span>
          </div>
          {t.description && <Typography.Paragraph style={{ fontSize: 'var(--oa-fs-caption)', marginBottom: 4 }}>{t.description}</Typography.Paragraph>}
          {t.acceptance.length > 0 && (
            <div>
              <Typography.Text strong style={{ fontSize: 'var(--oa-fs-caption)' }}>验收标准</Typography.Text>
              <ol style={{ margin: '4px 0', paddingLeft: 20, fontSize: 'var(--oa-fs-caption)', lineHeight: 1.8 }}>
                {t.acceptance.map((a, i) => <li key={i}>{a}</li>)}
              </ol>
            </div>
          )}
          <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>
            负责人：{t.assignee_type === 'agent' ? agentName(t.assignee_id) : `团队《${projectName(t.assignee_id)}》`} · 工程：{engName}
            {t.confirm_mode === 'auto' ? ' · 问一句（免确认）' : ''}
          </Typography.Text>
          {t.assignee_type === 'project' && (
            <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>
              执行环境来自团队《{projectName(t.assignee_id)}》（成员/协调者/项目绑定目录；项目归属工程则继承其默认值）
            </Typography.Text>
          )}
          <div style={{ fontSize: 'var(--oa-fs-caption)', color: 'var(--oa-fg-2)', background: 'var(--oa-bg-subtle)', borderRadius: 8, padding: '8px 10px' }} data-testid="task-context">
            <div style={{ fontWeight: 600, marginBottom: 4 }}>本次执行上下文</div>
            <div>生效目录：{detail.context.work_dir_effective || '（智能体默认目录）'}</div>
            {detail.context.work_dir && <div>任务目录：{detail.context.work_dir}</div>}
            <div>记忆作用域：{detail.context.memory_scope === 'engineering' ? `工程《${engName}》` : '无'}</div>
            {detail.context.engineering && (
              <div>默认知识库/方案：{detail.context.engineering.default_kb_id || '未设'} / {detail.context.engineering.default_profile_id || '未设'}</div>
            )}
          </div>
          {/* T7 阶段视图：父任务（parent_id 空）在字段栏下挂路线图条＋子任务卡；动作区置底不变 */}
          {!t.parent_id && (t.plan?.split || stageGroups.length > 0) && (
            <StageStrip plan={t.plan ?? null} groups={stageGroups} currentStageNo={t.stage_no} onOpenTask={setSubTaskId} />
          )}
          {/* 动作区（按状态；「已完成」只有用户能点——D5） */}
          <div style={{ display: 'flex', gap: 6, flexWrap: 'wrap', marginTop: 'auto', paddingTop: 8 }}>
            {t.status === 'todo' && (
              <Button size="small" type="primary" icon={<PlayCircleOutlined />} data-testid="task-detail-start" onClick={() => { launchTask(t.id); refresh() }}>启动</Button>
            )}
            {t.status === 'in_progress' && (
              <Button size="small" icon={<StopOutlined />} data-testid="task-detail-stop" onClick={() => doAction(() => api.stopTask(t.id), '已请求停止')}>停止</Button>
            )}
            {t.status === 'waiting' && t.waiting_kind === 'deliverable' && (
              <>
                <Button size="small" type="primary" icon={<CheckOutlined />} data-testid="task-detail-confirm" onClick={() => doAction(() => api.confirmTask(t.id), '已完成')}>确认完成</Button>
                <Button size="small" icon={<RedoOutlined />} data-testid="task-detail-reject" onClick={() => { setRejectText(''); setRejectOpen(true) }}>打回</Button>
              </>
            )}
            {t.status === 'waiting' && t.waiting_kind === 'failed' && (
              <Button size="small" type="primary" icon={<RedoOutlined />} data-testid="task-detail-retry" onClick={() => { launchTask(t.id); refresh() }}>重试</Button>
            )}
            {t.conversation_id && (
              <Button size="small" type="text" data-testid="task-detail-process" onClick={() => setDrawerOpen(true)}>
                展开过程{t.status === 'waiting' && (t.waiting_kind === 'question' || t.waiting_kind === 'approval' || t.waiting_kind === 'decision') ? '（答复/审批在此）' : ''}
              </Button>
            )}
            {open && (
              <Button size="small" type="text" onClick={() => doAction(() => api.cancelTask(t.id), '已取消')}>取消任务</Button>
            )}
            {!open && (
              <Button size="small" type="text" danger icon={<DeleteOutlined />} onClick={() => doAction(async () => { await api.deleteTask(t.id); onDeleted() })}>删除</Button>
            )}
            {!t.parent_id && t.plan?.split && t.status === 'done' && (
              <Button size="small" type="text" icon={<RedoOutlined />} loading={distilling}
                onClick={async () => {
                  setDistilling(true)
                  try {
                    setDraft(await api.taskDistill(t.id))
                  } catch (e: any) {
                    showToast(e.message, 'err')
                  } finally {
                    setDistilling(false)
                  }
                }}
                data-testid="task-distill">
                沉淀为工作流技能
              </Button>
            )}
          </div>
        </div>

        {/* 右：时间线（124 号 §4.4 四类条目：运行卡/评论/状态记录/交付卡——REQ-639） */}
        <div style={{ flex: 1, minWidth: 0, overflowY: 'auto' }} data-testid="task-timeline">
          <Typography.Text strong style={{ fontSize: 'var(--oa-fs-caption)' }}>时间线</Typography.Text>
          {/* T7 计划预览卡：路线图待确认（waiting·decision＋plan.split）时置于时间线顶部 */}
          {!t.parent_id && t.status === 'waiting' && t.waiting_kind === 'decision' && t.plan?.split && (
            <div style={{ marginTop: 8 }}>
              <PlanPreviewCard taskId={t.id} plan={t.plan} onDone={refresh} />
            </div>
          )}
          {timeline.length === 0 ? (
            <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)', display: 'block', marginTop: 8 }}>
              暂无记录——启动任务后这里会记录每次运行与状态变化。
            </Typography.Text>
          ) : (
            <ul style={{ margin: '8px 0 0', paddingLeft: 0, listStyle: 'none', display: 'flex', flexDirection: 'column', gap: 8 }}>
              {timeline.map((it) => (
                <li key={it.kind + it.id} style={{ border: '1px solid var(--oa-line)', borderRadius: 8, padding: '6px 10px', fontSize: 'var(--oa-fs-caption)' }}>
                  {it.kind === 'status' && it.status && (
                    <span>
                      <Tag style={{ margin: 0, fontSize: 'var(--oa-fs-caption)' }}>{STATUS_LABEL[it.status.to_status as TaskStatus] ?? it.status.to_status}{it.status.waiting_kind ? `·${WAITING_LABEL[it.status.waiting_kind] ?? it.status.waiting_kind}` : ''}</Tag>{' '}
                      <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>
                        {it.status.from_status !== it.status.to_status ? `${STATUS_LABEL[it.status.from_status as TaskStatus] ?? it.status.from_status} → ` : ''}
                        {it.status.reason}
                        {it.status.run_id ? ` · run ${it.status.run_id.slice(0, 8)}` : ''} · {it.status.actor === 'user' ? '用户' : '系统'} · {it.status.created_at.slice(0, 19).replace('T', ' ')}
                      </Typography.Text>
                    </span>
                  )}
                  {it.kind === 'comment' && it.comment && (
                    <span>
                      <Typography.Text style={{ fontSize: 'var(--oa-fs-caption)' }}>{it.comment.content}</Typography.Text>
                      <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)', display: 'block', marginTop: 2 }}>
                        评论{it.comment.run_id ? ` · 触发 run ${it.comment.run_id.slice(0, 8)}` : ''} · {it.comment.created_at.slice(0, 19).replace('T', ' ')}
                      </Typography.Text>
                    </span>
                  )}
                  {it.kind === 'run' && it.run && (
                    <span data-testid={`timeline-run-${it.run_id}`}>
                      <Tag style={{ margin: 0, fontSize: 'var(--oa-fs-caption)' }}>运行</Tag>{' '}
                      <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>
                        {RUN_REASON_LABEL[it.run.reason ?? ''] ?? it.run.reason ?? ''}
                        {typeof it.run.elapsed_ms === 'number' && it.run.elapsed_ms > 0 ? ` · ${it.run.elapsed_ms >= 1000 ? `${(it.run.elapsed_ms / 1000).toFixed(1)}s` : `${it.run.elapsed_ms}ms`}` : ''}
                        {typeof it.run.total_tokens === 'number' && it.run.total_tokens > 0 ? ` · ${it.run.total_tokens} tokens` : ''}
                        {it.run_id ? ` · run ${it.run_id.slice(0, 8)}` : ''}
                        {it.run.started_at ? ` · ${it.run.started_at.slice(0, 19).replace('T', ' ')}` : ''}
                      </Typography.Text>
                      {(it.run.members ?? []).length > 0 && (
                        <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)', display: 'block', marginTop: 2 }} data-testid={`timeline-members-${it.run_id}`}>
                          成员分工：{(it.run.members ?? []).map((m) => `${m.agent} ${m.total_tokens}t`).join(' · ')}
                        </Typography.Text>
                      )}
                    </span>
                  )}
                  {it.kind === 'deliverable' && it.deliverable && (
                    <DeliverableCard
                      d={it.deliverable}
                      engineering={detail.context.engineering}
                      taskWaiting={t.status === 'waiting' && t.waiting_kind === 'deliverable'}
                      onConfirm={() => doAction(() => api.confirmTask(t.id), '已完成')}
                      onReject={() => { setRejectText(''); setRejectOpen(true) }}
                    />
                  )}
                </li>
              ))}
            </ul>
          )}
        </div>
      </div>

      {/* 底部评论框（「触发运行」开关——124 号 §6） */}
      <div style={{ borderTop: '1px solid var(--oa-line)', padding: '8px 20px', display: 'flex', gap: 8, alignItems: 'center' }} data-testid="task-comment-bar">
        <Input
          size="small"
          placeholder={t.status === 'in_progress' ? '插话（运行中＝安全点接续）…' : '评论或补充要求…'}
          value={comment}
          onChange={(e) => setComment(e.target.value)}
          onPressEnter={sendComment}
          disabled={t.status === 'done' || t.status === 'cancelled'}
          data-testid="task-comment-input"
        />
        <Tooltip title="开启后发送评论会触发一次运行（运行中＝插话接续；否则发起新运行）；关闭=只留评论">
          <span style={{ fontSize: 'var(--oa-fs-caption)', whiteSpace: 'nowrap' }}>
            <Switch size="small" checked={trigger} onChange={setTrigger} data-testid="task-comment-trigger" /> 触发运行
          </span>
        </Tooltip>
        <Button size="small" type="primary" loading={sending} disabled={!comment.trim() || t.status === 'done' || t.status === 'cancelled'} onClick={sendComment} data-testid="task-comment-send">发送</Button>
      </div>

      {/* 打回 Modal（意见必填——落评论并发起新运行，124 号 §4.4 动作面） */}
      <Modal
        title={`打回「${t.title}」`}
        open={rejectOpen}
        onCancel={() => setRejectOpen(false)}
        onOk={() => {
          const content = rejectText.trim()
          if (!content) {
            showToast('打回意见不能为空', 'err')
            return
          }
          setRejectOpen(false)
          api.rejectTask(t.id, content, (ev) => {
            if (ev.event === 'run.finished' || ev.event === 'run.error') refresh()
          })
          showToast('已打回——正在按意见重跑')
        }}
        okText="打回并重跑"
        cancelText="取消"
      >
        <Input.TextArea
          autoSize={{ minRows: 3, maxRows: 6 }}
          placeholder="哪里不符合验收？要改什么（意见会作为评论落时间线，并发起新一轮运行）"
          value={rejectText}
          onChange={(e) => setRejectText(e.target.value)}
          data-testid="task-reject-input"
        />
      </Modal>

      {/* 沉淀草稿 Modal（REQ-643 T8）：取走通编排的实际阶段/子任务结构生成草稿——用户改认后入库 */}
      <Modal
        title="沉淀为工作流技能（草稿确认）"
        open={draft !== null}
        onCancel={() => setDraft(null)}
        onOk={async () => {
          if (!draft) return
          try {
            await api.createSkill({ name: draft.name, description: draft.description, instruction: draft.instruction, tools: [], enabled: true })
            showToast('工作流技能已入库——可在技能模块查看/修改')
            setDraft(null)
          } catch (e: any) {
            showToast(e.message, 'err')
          }
        }}
        okText="确认入库"
        cancelText="取消"
        width={640}
      >
        <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
          <Input size="small" value={draft?.name ?? ''} onChange={(e) => draft && setDraft({ ...draft, name: e.target.value })} placeholder="技能名" data-testid="task-distill-name" />
          <Input size="small" value={draft?.description ?? ''} onChange={(e) => draft && setDraft({ ...draft, description: e.target.value })} placeholder="描述（参与技能匹配）" />
          <Input.TextArea
            autoSize={{ minRows: 10, maxRows: 18 }}
            value={draft?.instruction ?? ''}
            onChange={(e) => draft && setDraft({ ...draft, instruction: e.target.value })}
            placeholder="技能正文（怎么出计划：适用判断/阶段/复杂度）"
            style={{ fontFamily: 'monospace', fontSize: 'var(--oa-fs-caption)' }}
            data-testid="task-distill-instruction"
          />
          <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>
            草稿取自本次走通的编排（实际阶段与门＋已落实子任务）；入库后作为普通技能可改可删，编排器出路线图时按描述匹配参照。
          </Typography.Text>
        </div>
      </Modal>

      {/* 「展开过程」抽屉（124 号 §6）：绑定会话 ChatWindow——可看可插话；挂起答复/审批卡复用内建能力 */}
      <Drawer
        title={`执行过程 · ${t.title}`}
        open={drawerOpen}
        onClose={() => setDrawerOpen(false)}
        width={720}
        destroyOnHidden
        data-testid="task-process-drawer"
      >
        {detail.conversation && (
          <ChatWindow
            conversation={detail.conversation}
            agents={agents}
            projects={[]}
            engineerings={engineerings}
            onConversationUpdated={refresh}
          />
        )}
      </Drawer>
    </div>
  )
}

/** 新建工程向导（REQ-590/M431 三选起点；前身 WorkspaceModal——文案随模块更名「工程」）：
 *  ①全新空 ②从现有工程复制默认值（快照继承：源后续改动不回传）③场景模板起
 *  （内容单源 seeds/workspace-templates/，仅预填命名引导与描述）。零后端——POST /api/engineerings
 *  全结构体透传，复制起点由前端快照三默认字段。 */
type EngOrigin = 'blank' | 'copy' | 'template'

const ENG_TEMPLATES = (() => {
  try {
    const parsed = JSON.parse(ENG_TEMPLATES_RAW as string) as { templates: { key: string; label: string; description: string; guidance: string }[] }
    return parsed.templates ?? []
  } catch {
    return [] // 模板单源解析失败=向导降级为两起点（不阻塞建工程主流程）
  }
})()

function EngineeringModal({ onClose, onCreated, engineerings }: { onClose: () => void; onCreated: (id: string) => void; engineerings: Engineering[] }) {
  const { showToast } = useUI()
  const [form] = Form.useForm()
  const [saving, setSaving] = useState(false)
  const [origin, setOrigin] = useState<EngOrigin>('blank')
  const [sourceId, setSourceId] = useState<string | undefined>(undefined)
  const [templateKey, setTemplateKey] = useState<string | undefined>(undefined)
  // 预览名称解析（copy 起点）：沿 EngineeringSidePanel 同源清单（KB 全量/方案 running/智能体全量）
  const [refs, setRefs] = useState<{ kbs: [string, string][]; profiles: [string, string][]; agents: [string, string][] } | null>(null)
  useEffect(() => {
    if (origin !== 'copy' || refs) return
    Promise.all([
      api.listKBs().catch(() => [] as KnowledgeBase[]),
      api.listRuntimeProfiles().catch(() => [] as RuntimeProfile[]),
      api.listAgents().catch(() => [] as Agent[]),
    ]).then(([kbs, profiles, agents]) => {
      setRefs({
        kbs: (kbs as KnowledgeBase[]).map((k) => [k.id, k.name]),
        profiles: (profiles as RuntimeProfile[]).filter((p) => p.status === 'running').map((p) => [p.id, p.name || p.id]),
        agents: (agents as Agent[]).map((a) => [a.id, a.is_builtin ? `${a.name}（内置）` : a.name]),
      })
    })
  }, [origin, refs])

  const source = origin === 'copy' ? engineerings.find((w) => w.id === sourceId) : undefined
  const template = origin === 'template' ? ENG_TEMPLATES.find((t) => t.key === templateKey) : undefined

  const pickTemplate = (key?: string) => {
    setTemplateKey(key)
    const tpl = ENG_TEMPLATES.find((t) => t.key === key)
    if (tpl) form.setFieldsValue({ description: tpl.description })
  }

  const submit = async () => {
    let v: any
    try {
      v = await form.validateFields()
    } catch {
      return
    }
    setSaving(true)
    try {
      // 快照继承：复制起点把源工程三默认落新工程自身列（改动不回传；空值=未设置同既有零值语义）
      const payload: Partial<Engineering> = { name: v.name, description: v.description ?? '' }
      if (origin === 'copy' && source) {
        payload.default_kb_id = source.default_kb_id || ''
        payload.default_profile_id = source.default_profile_id || ''
        payload.default_agent_id = source.default_agent_id || ''
      }
      const eng = await api.createEngineering(payload)
      onCreated(eng.id)
    } catch (e: any) {
      showToast(e.message, 'err')
      setSaving(false)
    }
  }

  const resolveName = (list: [string, string][] | null, id: string): string => {
    if (!id) return '未设置'
    const hit = list?.find(([k]) => k === id)
    return hit ? hit[1] : `${id.slice(0, 8)}…（源值当前不可解析——创建后可调整）`
  }

  return (
    <Modal
      title="新建工程"
      open
      onCancel={onClose}
      onOk={submit}
      okText="创建"
      confirmLoading={saving}
      destroyOnHidden
      width={560}
    >
      <Form form={form} layout="vertical" requiredMark={false}>
        <Form.Item label="起点" style={{ marginBottom: 12 }}>
          <Segmented
            value={origin}
            onChange={(v) => setOrigin(v as EngOrigin)}
            options={[
              { value: 'blank', label: '全新空工程' },
              { value: 'copy', label: '复制现有工程默认值' },
              { value: 'template', label: '场景模板起' },
            ]}
            data-testid="eng-wizard-origin"
          />
        </Form.Item>
        {origin === 'copy' && (
          <Form.Item label="源工程（快照继承其会话默认值）" style={{ marginBottom: 12 }}>
            <Select
              allowClear
              showSearch
              optionFilterProp="label"
              placeholder="选择要复制默认值的工程"
              value={sourceId}
              onChange={setSourceId}
              options={engineerings.map((w) => ({ value: w.id, label: w.name }))}
              data-testid="eng-wizard-copy-source"
            />
          </Form.Item>
        )}
        {origin === 'template' && (
          <Form.Item label="场景模板" style={{ marginBottom: 12 }}>
            <Select
              allowClear
              placeholder="选择场景模板（预填描述与配置指引）"
              value={templateKey}
              onChange={pickTemplate}
              options={ENG_TEMPLATES.map((t) => ({ value: t.key, label: t.label }))}
              data-testid="eng-wizard-template"
            />
          </Form.Item>
        )}
        <Form.Item name="name" label="名称" rules={[{ required: true, message: '名称必填' }]}>
          <Input placeholder="这个工程推进哪类事？" data-testid="eng-wizard-name" />
        </Form.Item>
        <Form.Item name="description" label="描述">
          <Input.TextArea
            autoSize={{ minRows: 2, maxRows: 4 }}
            placeholder="一句话描述这个场景（可选）。例：机器学习论文研读——任务默认使用论文知识库与对应本体方案"
          />
        </Form.Item>
        <div
          data-testid="eng-wizard-preview"
          style={{ border: '1px dashed var(--oa-line)', borderRadius: 8, padding: '8px 12px', marginBottom: 4, fontSize: 'var(--oa-fs-caption)', color: 'var(--oa-fg-2)' }}
        >
          {origin === 'blank' && <div>将携带的默认值：无——创建后可在右侧板「会话默认值」配置（任务会话暂回落平台助手/不启用召回）。</div>}
          {origin === 'copy' && !source && <div>选择源工程后，此处预览将复制过去的默认值清单。</div>}
          {origin === 'copy' && source && (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 2 }} data-testid="eng-wizard-preview-copy">
              <div>将携带的默认值（快照继承自「{source.name}」，创建后源改动不回传）：</div>
              <div data-testid="eng-wizard-preview-kb">· 默认知识库：{refs ? resolveName(refs.kbs, source.default_kb_id) : '解析中…'}</div>
              <div data-testid="eng-wizard-preview-profile">· 默认本体方案：{refs ? resolveName(refs.profiles, source.default_profile_id) : '解析中…'}{source.default_profile_id && refs && !refs.profiles.some(([k]) => k === source.default_profile_id) ? '（源值当前不在 running 列表——创建后可调整）' : ''}</div>
              <div data-testid="eng-wizard-preview-agent">· 默认智能体：{refs ? resolveName(refs.agents, source.default_agent_id) : '解析中…'}</div>
              {source.default_kb_id === '' && source.default_profile_id === '' && source.default_agent_id === '' && (
                <div>源工程未配置默认值——创建后可在右侧板配置。</div>
              )}
            </div>
          )}
          {origin === 'template' && (
            <div data-testid="eng-wizard-preview-template">
              {template ? (
                <>
                  <div>模板「{template.label}」将预填描述（可改）；{template.guidance}</div>
                  <div>默认值不在模板内预置——创建后按上述指引配置。</div>
                </>
              ) : (
                <div>选择场景模板后，此处显示将预填的内容与配置指引。</div>
              )}
            </div>
          )}
        </div>
      </Form>
    </Modal>
  )
}
