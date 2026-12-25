import { useEffect, useMemo, useRef, useState } from 'react'
import { Alert, Badge, Breadcrumb, Button, Drawer, Form, Input, Modal, Segmented, Select, Spin, Splitter, Switch, Tag, Tooltip, Typography, Upload } from 'antd'
import type { InputRef } from 'antd'
import {
  ApartmentOutlined,
  ArrowLeftOutlined,
  ArrowRightOutlined,
  AuditOutlined,
  CheckOutlined,
  ClockCircleOutlined,
  DeleteOutlined,
  DeploymentUnitOutlined,
  ExclamationCircleOutlined,
  FolderOpenOutlined,
  FolderOutlined,
  HistoryOutlined,
  LinkOutlined,
  PartitionOutlined,
  PlayCircleOutlined,
  ProfileOutlined,
  QuestionCircleOutlined,
  ReadOutlined,
  RedoOutlined,
  StopOutlined,
  UploadOutlined,
  WarningOutlined,
} from '@ant-design/icons'
import { api } from '../api/client'
import { SectionHeader, StatusTag, TypeTag, type StatusTone } from '../components/templates'
import type { Agent, Engineering, KnowledgeBase, Project, RunEventDTO, RuntimeProfile, Skill, Task, TaskDeliverable, TaskDetailResp, TaskStageGroup, TaskStatus, TaskTimelineItem } from '../api/types'
import { readReplayFile, type ReplayEnvelope } from '../lib/replayFile' // REQ-669-5da8：回放文件校验单源（与轨迹抽屉共用）
import EventReplayDrawer from '../components/EventReplayDrawer'
import OfflineTaskProcessDrawer from '../components/OfflineTaskProcessDrawer' // REQ-669 迭代：task_process 文件→离线过程视图
// REQ-590/M431：场景模板单源（seeds/workspace-templates——?raw 编译期内联，沿 REQ-505 单源先例；改 seeds 文件即改向导模板）
import ENG_TEMPLATES_RAW from '../../../seeds/workspace-templates/templates.json?raw'
import { useUI } from '../store/ui'
import { gotoConversation } from '../lib/deepLink' // REQ-673：任务详情跳转到实际执行会话（按 scope 分流到项目/工程/智能体页）
import { SIDEBAR_WIDTH, sidebarDefaultSize, sidebarRemember, innerPanelWidth } from '../lib/layout'
import { pushRecent } from '../lib/recent' // REQ-616-aa64/M424-aa64 A7（121 号 R3）
import { notifyPending } from '../lib/notify' // REQ-395：任务进「等你」且页面不可见时系统通知（124 号 §4.5）
import Sidebar from '../components/Sidebar'
import ChatWindow from '../components/ChatWindow'
import SaveToNotebookModal from '../components/SaveToNotebookModal'
import EngineeringSidePanel, { type EngineeringPanelView } from '../components/EngineeringSidePanel'
// REQ-654/656：计划预览卡（依赖/负责人）与阶段视图（节点状态/受阻处置）——自本页抽出
import { PlanPreviewCard, StageStrip, assigneeOptions, NODE_STATE_LABEL } from '../components/PlanNodes'
// REQ-657-2230：父任务级过程视图（指标＋节点状态图＋合并事件＋回放导出）——自本页抽出
import TaskProcessView from '../components/TaskProcessView'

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

  /** 一句话建任务（TaskBoard 快捷建提交）：负责人缺省=工程默认智能体；「问一句」=auto＋建即跑；
   *  REQ-674-6dc7：补详情新增目标（description）——留空取一句话标题（详情「目标」区与智能体简报不再空白） */
  const quickCreate = async (title: string, opts: { acceptance?: string[]; assigneeId?: string; assigneeType?: 'agent' | 'project'; workDir?: string; auto?: boolean; skillId?: string; description?: string }) => {
    if (!activeEngineering) {
      showToast('先在左侧选择一个工程，再建任务', 'err')
      return
    }
    try {
      const t = await api.createTask({
        engineering_id: activeEngineering.id,
        title,
        description: (opts.description ?? '').trim() || title,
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
                skills={skills}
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
              projects={projects}
              open={sidePanelOpen}
              view={panelView}
              onViewChange={setPanelView}
              onOpenChange={setSidePanelOpen}
              onChanged={reload}
            />
          )}
        </div>

        {createOpen && <EngineeringModal onClose={() => setCreateOpen(false)} onCreated={onEngineeringCreated} engineerings={engineerings} projects={projects} />}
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
/** 状态记录节点配色：完成=ok、取消/跳过=灰、等待=warn，其余（进行/待开始）=主色 */
const TL_DOT: Record<string, string> = { done: 'dot-ok', cancelled: 'dot-dim', skipped: 'dot-dim', waiting: 'dot-warn' }

/** 状态记录原因里的人话判据：状态机写入的是内部记号（suspended/run_started/interrupted/wake_limit…），
 *  只有人读的句子（含中文，如子任务上卷的「子任务等你：…」）才在界面露出——任务卡头部与时间线同口径 */
const HUMAN_REASON = /[\u4e00-\u9fff]/

/** 等你提示（REQ-662 迭代，任务卡头部）：按等待子类给出「要你做什么」的一句话；运行失败用 danger 配色 */
const WAIT_HINT: Record<string, { tone: 'warn' | 'danger'; icon: JSX.Element; text: string }> = {
  question: { tone: 'warn', icon: <QuestionCircleOutlined />, text: '负责人有问题等你回答——答复后继续执行' },
  approval: { tone: 'warn', icon: <AuditOutlined />, text: '有操作等你审批——批准或拒绝后继续执行' },
  decision: { tone: 'warn', icon: <ApartmentOutlined />, text: '有事项等你裁决' },
  deliverable: { tone: 'warn', icon: <ExclamationCircleOutlined />, text: '交付待你确认——对照验收标准核对，满意就确认完成，不满意就打回重做' },
  failed: { tone: 'danger', icon: <WarningOutlined />, text: '运行失败——可直接重试，或展开过程查看原因' },
}

/** 知识库／本体方案名称缓存（任务卡「执行上下文」显示名称而非 id）：模块级 60s 缓存——详情轮询刷新不重复请求 */
let refNamesCache: { at: number; data: Promise<{ kb: Map<string, string>; profile: Map<string, string> }> } | null = null
function useRefNames() {
  const [names, setNames] = useState<{ kb: Map<string, string>; profile: Map<string, string> }>({ kb: new Map(), profile: new Map() })
  useEffect(() => {
    if (!refNamesCache || Date.now() - refNamesCache.at > 60000) {
      refNamesCache = {
        at: Date.now(),
        data: Promise.all([
          api.listKBs().catch(() => [] as KnowledgeBase[]),
          api.listRuntimeProfiles().catch(() => [] as RuntimeProfile[]),
        ]).then(([kbs, profiles]) => ({
          kb: new Map(kbs.map((k) => [k.id, k.name])),
          profile: new Map(profiles.map((p) => [p.id, p.name || p.id])),
        })),
      }
    }
    let alive = true
    refNamesCache.data.then((d) => { if (alive) setNames(d) })
    return () => { alive = false }
  }, [])
  return names
}

/** 交付卡（REQ-639-9ff3/M447-9ff3，124 号 §4.4）：摘要＋产物（存笔记本）＋未完成/未验证＋
 *  structured=false 兜底如实标注＋动作（确认完成/打回——仅等你·待确认交付）。
 *  REQ-673：产物名可点击弹框预览——file_id 走项目文件链（getProjectFileByID→dir-file），
 *  否则走任务生效工作根（GET /api/tasks/{id}/file，1MB 文本）；链路互为回退。 */
function DeliverableCard({
  d,
  taskId,
  engineering,
  taskWaiting,
  onConfirm,
  onReject,
}: {
  d: TaskDeliverable
  taskId: string
  engineering?: Engineering | null
  taskWaiting: boolean
  onConfirm: () => void
  onReject: () => void
}) {
  const [saveTarget, setSaveTarget] = useState<{ name: string; path?: string; size?: number; file_id?: string } | null>(null)
  // REQ-673：产物预览弹框（加载中/错误/内容三态分离）
  const [pv, setPv] = useState<{ name: string; path: string; content: string } | null>(null)
  const [pvErr, setPvErr] = useState<string | null>(null)
  const [pvLoading, setPvLoading] = useState(false)
  const openArtifact = async (a: { file_id?: string; name: string; path?: string }) => {
    setPv(null)
    setPvErr(null)
    setPvLoading(true)
    const tryTaskFile = async (p: string) => await api.getTaskFile(taskId, p)
    try {
      let content = ''
      let shown = a.path || a.name
      if (a.file_id) {
        const meta = await api.getProjectFileByID(a.file_id)
        shown = meta.path
        try {
          content = await api.getProjectDirFile(meta.project_id, meta.path)
        } catch {
          // 项目目录里已不在（如产物写在任务工作根）→ 回退任务生效目录按绝对路径读取
          if (!a.path) throw new Error(meta.path)
          shown = a.path
          content = await tryTaskFile(a.path)
        }
      } else if (a.path) {
        content = await tryTaskFile(a.path)
      } else {
        throw new Error('无 file_id 且未记录路径')
      }
      setPv({ name: a.name, path: shown, content })
    } catch (e: any) {
      setPvErr(`${a.name}: ${e.message}`)
    } finally {
      setPvLoading(false)
    }
  }
  const closePv = () => { setPv(null); setPvErr(null); setPvLoading(false) }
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
                {/* REQ-673：产物名可点击预览（1MB 文本；title 悬停看完整路径） */}
                <a style={{ cursor: 'pointer' }} title={a.path || a.name} onClick={() => openArtifact(a)}>{a.name}</a>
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
      {/* REQ-673：产物预览弹框——路径可复制，正文与文件视图同款发丝预览样式 */}
      <Modal
        open={pvLoading || !!pv || !!pvErr}
        title={pv?.name || '产物预览'}
        onCancel={closePv}
        footer={null}
        width={720}
        destroyOnHidden
      >
        {pvLoading && <div style={{ textAlign: 'center', padding: 24 }}><Spin /></div>}
        {pvErr && !pvLoading && <Alert type="warning" showIcon title={pvErr} />}
        {pv && !pvLoading && (
          <>
            <Typography.Text className="task-kv-mono" copyable={{ text: pv.path }} style={{ fontSize: 'var(--oa-fs-caption)', display: 'block', marginBottom: 6 }}>
              {pv.path}
            </Typography.Text>
            <pre className="proj-preview" style={{ maxHeight: 420 }}>{pv.content}</pre>
          </>
        )}
      </Modal>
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

/** 任务板（右窗·未选中任务，124 号 §6）：顶部一句话建任务（可展开补目标/验收/负责人/目录，可切「问一句」）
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
  onQuickCreate: (title: string, opts: { acceptance?: string[]; assigneeId?: string; assigneeType?: 'agent' | 'project'; workDir?: string; auto?: boolean; skillId?: string; description?: string }) => void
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
  const [desc, setDesc] = useState('') // REQ-674-6dc7：目标（补详情；留空取一句话标题）
  const [creating, setCreating] = useState(false)
  const inputRef = useRef<InputRef>(null)
  useEffect(() => {
    inputRef.current?.focus() // 快捷建聚焦（quickFocusTick 变化经 key 重建触发）
  }, [])

  // REQ-669-5da8：导入回放文件（任务板级入口——选中工程即可达，不依赖本地已有父任务；离线查看
  // 其他环境/工程导出的任务执行过程。纯前端渲染零 API 请求不写本地库，校验单源 lib/replayFile）
  // REQ-669 迭代：task_process（父任务全家）文件路由到离线过程视图（节点图＋过程线＋指标同构活体视图）；
  // 单 run 文件保持事件步进器
  const [replay, setReplay] = useState<{ title: string; events: RunEventDTO[]; merged: boolean } | null>(null)
  const [processEnv, setProcessEnv] = useState<ReplayEnvelope | null>(null)
  const importReplay = async (file: File): Promise<boolean> => {
    try {
      const r = await readReplayFile(file)
      if (r.merged) setProcessEnv(r)
      else setReplay({ title: r.title, events: r.events, merged: r.merged })
      showToast(`${r.title}${r.honestNote}`)
    } catch (e: any) {
      showToast(e?.message ?? '回放文件解析失败', 'err')
    }
    return false // 阻断 antd Upload 自动上传
  }

  const submit = async () => {
    const t = title.trim()
    if (!t) return
    setCreating(true)
    try {
      await onQuickCreate(t, {
        description: desc,
        acceptance: acceptanceText.split('\n').map((s) => s.trim()).filter(Boolean),
        assigneeId,
        assigneeType,
        workDir,
        auto,
        skillId,
      })
      setTitle('')
      setDesc('')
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
  // REQ-661：工程设了默认团队且其绑定了目录时，建任务留空工作目录即预填该目录（服务端写时复制）
  const defaultTeamDir = projects.find((p) => p.id === eng.default_project_id)?.local_dir ?? ''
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
      {/* 一句话建任务（TaskQuickCreate）：折叠=标题一行；展开=目标/验收（每行一条）/负责人/工作目录＋「问一句」（REQ-674-6dc7） */}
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
              placeholder="目标（可选；留空取一句话标题）"
              autoSize={{ minRows: 2, maxRows: 4 }}
              value={desc}
              onChange={(e) => setDesc(e.target.value)}
              data-testid="eng-task-quick-desc"
            />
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
                // REQ-640：负责人=项目（团队）——跨工程全部项目可选；执行环境来自该项目（D8）；
                // 候选单源 assigneeOptions（与路线图预览卡一致，REQ-656）
                options={assigneeOptions(agents, projects)}
                data-testid="eng-task-quick-assignee"
              />
              <Input
                size="small"
                style={{ flex: 1 }}
                placeholder={
                  // REQ-661：工程设了默认团队且其绑定了目录 → 留空即预填该目录（写时复制）
                  defaultTeamDir ? `工作目录（可选；留空取默认团队目录 ${defaultTeamDir}）` : '工作目录（可选，绝对路径；~ 自动展开）'
                }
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
        <span style={{ flex: 1 }} />
        {/* REQ-669-5da8：导入回放文件——离线查看其他环境/工程导出的任务执行过程（只读不写本地库） */}
        <Tooltip title="导入回放文件：离线查看其他环境导出的任务执行过程（只读，不写入本地库）">
          <Upload accept=".json,application/json" showUploadList={false} beforeUpload={importReplay}>
            <Button size="small" icon={<UploadOutlined />} data-testid="eng-board-import-replay">导入回放</Button>
          </Upload>
        </Tooltip>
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

      {/* REQ-669-5da8：导入回放的离线播放抽屉（纯本地渲染；标题用文件自带 source——
          查看的是文件来源任务的过程，与当前工程无数据关联）。
          REQ-669 迭代：task_process 全家文件→离线过程视图（同构活体过程视图）；单 run 文件→事件步进器。
          REQ-671-220a：「存为本地任务」实例化入口（预选当前工程；建成深链任务详情） */}
      {processEnv && (
        <OfflineTaskProcessDrawer
          env={processEnv}
          open
          onClose={() => setProcessEnv(null)}
          defaultEngineeringId={eng.id}
          onCreated={(taskId) => {
            onChanged() // 新任务先入列表，深链才有落点（activeTask 派生自 tasks）
            onOpenTask(taskId)
          }}
        />
      )}
      <EventReplayDrawer
        conversationId=""
        title={replay?.title ?? ''}
        open={!!replay}
        onClose={() => setReplay(null)}
        offlineEvents={replay?.events}
        merged={replay?.merged}
      />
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
  skills = [],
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
  /** 技能清单（任务卡「工作流技能」要点按 id 显示名称；缺省为空只显示 id） */
  skills?: Skill[]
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
  // REQ-657-2230：右窗视图切换（时间线／过程）——只对有子任务的父任务开放；默认「过程」（REQ-662-4e07 醒目化＋默认过程）
  const [pane, setPane] = useState<'timeline' | 'process'>('process')
  // T8 沉淀面：整体确认后可把走通的编排沉淀为工作流技能草稿（确认后入库）
  const [draft, setDraft] = useState<{ name: string; description: string; instruction: string } | null>(null)
  const [distilling, setDistilling] = useState(false)
  const names = useRefNames()
  // REQ-662 迭代：任务卡（详情左栏）宽度可拖拽并记忆；右窗容器引用供「查看路线图」回卷到顶
  const card = useMemo(() => innerPanelWidth('task-card', 360, 280, 640), [])
  const sideRef = useRef<HTMLDivElement>(null)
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
  useEffect(() => setPane('process'), [taskId])
  // REQ-662-4e07 迭代：时间线按运行轮次分组——同 run_id 的条目聚为一轮（run 汇总卡作轮头），无 run_id 的
  // 条目（人工动作：确认/打回/评论等）独立成节点；轮次编号按时间旧→新为第 1..N 轮（列表新→旧展示）
  type TlRound = { kind: 'round'; key: string; runId: string; run?: TaskTimelineItem; items: TaskTimelineItem[]; pos: number; no?: number }
  type TlSingle = { kind: 'single'; key: string; item: TaskTimelineItem; pos: number }
  const tlBlocks = useMemo<(TlRound | TlSingle)[]>(() => {
    const blocks: (TlRound | TlSingle)[] = []
    const byRun = new Map<string, TlRound>()
    timeline.forEach((it, pos) => {
      const rid = (it.run_id || '').trim()
      if (!rid) {
        blocks.push({ kind: 'single', key: it.kind + it.id, item: it, pos })
        return
      }
      let r = byRun.get(rid)
      if (!r) {
        r = { kind: 'round', key: 'round-' + rid, runId: rid, items: [], pos }
        byRun.set(rid, r)
        blocks.push(r)
      }
      if (it.kind === 'run' && !r.run) r.run = it
      else r.items.push(it)
    })
    const total = blocks.filter((b) => b.kind === 'round').length
    let seen = 0
    for (const b of blocks) {
      if (b.kind === 'round') {
        seen++
        b.no = total - seen + 1
      }
    }
    return blocks
  }, [timeline])
  const tlDateLabel = (d: string) => `${d.slice(5, 7)} 月 ${d.slice(8, 10)} 日`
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
  // REQ-657-2230：顶层任务开放「过程」视图；REQ-671 二迭代（2026-12-23）放开到全部顶层任务——
  // 无拆分计划的简单任务也有过程线（编排器会话的事件）与导出入口（已了结即可导出），不再只有时间线
  const processable = !t.parent_id
  // REQ-662-4e07 醒目切换：过程选项带「等你／受阻」节点角标——有要处理的事一眼可见
  const waitCount = stageGroups.flatMap((g) => g.nodes ?? []).filter((n) => n.state === 'waiting' || n.state === 'blocked').length
  // REQ-662-4e07：时间线条目渲染（轮次块子条目与独立节点共用）
  const renderTlEntry = (it: TaskTimelineItem) => (
    <>
      {it.kind === 'status' && it.status && (
        <>
          <div className="task-tl-head">
            <Tag style={{ margin: 0, fontSize: 'var(--oa-fs-caption)' }}>{STATUS_LABEL[it.status.to_status as TaskStatus] ?? it.status.to_status}{it.status.waiting_kind ? `·${WAITING_LABEL[it.status.waiting_kind] ?? it.status.waiting_kind}` : ''}</Tag>
            {it.status.reason && HUMAN_REASON.test(it.status.reason) && <span className="task-tl-title">{it.status.reason}</span>}
          </div>
          <div className="task-tl-meta">
            {it.status.from_status !== it.status.to_status ? `${STATUS_LABEL[it.status.from_status as TaskStatus] ?? it.status.from_status} → ` : ''}
            {it.status.run_id ? `run ${it.status.run_id.slice(0, 8)} · ` : ''}
            {it.status.actor === 'user' ? '用户' : '系统'} · {it.status.created_at.slice(0, 19).replace('T', ' ')}
          </div>
        </>
      )}
      {it.kind === 'comment' && it.comment && (
        <>
          <div className="task-tl-head">
            <Tag style={{ margin: 0, fontSize: 'var(--oa-fs-caption)' }}>评论</Tag>
          </div>
          <div className="task-tl-body">{it.comment.content}</div>
          <div className="task-tl-meta">
            {it.comment.run_id ? `触发 run ${it.comment.run_id.slice(0, 8)} · ` : ''}{it.comment.created_at.slice(0, 19).replace('T', ' ')}
          </div>
        </>
      )}
      {it.kind === 'deliverable' && it.deliverable && (
        <DeliverableCard
          d={it.deliverable}
          taskId={t.id}
          engineering={detail.context.engineering}
          taskWaiting={t.status === 'waiting' && t.waiting_kind === 'deliverable'}
          onConfirm={() => doAction(() => api.confirmTask(t.id), '已完成')}
          onReject={() => { setRejectText(''); setRejectOpen(true) }}
        />
      )}
    </>
  )
  const engName = engineerings.find((w) => w.id === t.engineering_id)?.name ?? t.engineering_id
  const assigneeLabel = t.assignee_type === 'agent' ? agentName(t.assignee_id) : `团队《${projectName(t.assignee_id)}》`
  // REQ-662 迭代：任务卡头部的「等你」提示取最近一条落到当前状态的原因（时间线新→旧，首条命中即最新）；
  // 状态机写入的原因是内部记号（suspended/run_started/wake_limit…），只露出人话（含中文的，如子任务上卷）
  const waitReasonRaw = timeline.find((it) => it.kind === 'status' && it.status?.to_status === t.status)?.status?.reason ?? ''
  const waitReason = HUMAN_REASON.test(waitReasonRaw) ? waitReasonRaw : ''
  // 路线图待确认（等你裁决＋已出计划）：预览卡是此时的头等大事，两种视图下都置顶显示
  const planAwaiting = !t.parent_id && t.status === 'waiting' && t.waiting_kind === 'decision' ? !!t.plan?.split : false
  // 验收清单打勾口径：任务经用户确认完成才视为逐条认可；「问一句」自动了结的不打勾
  const verified = t.status === 'done' && t.confirm_mode !== 'auto'
  const deps = detail.node?.deps ?? []
  const upstream = detail.context.upstream ?? []
  const hasStages = !t.parent_id && (!!t.plan?.split || stageGroups.length > 0)
  const skillId = t.skill_id || t.plan?.skill_id || ''
  const refLabel = (id: string, m: Map<string, string>) => (id ? (m.get(id) ?? `${id.slice(0, 8)}…`) : '未设')
  const stamp = (s?: string) => (s ? s.slice(5, 16).replace('T', ' ') : '')
  /** 依赖/上游芯片的色调：完成=ok、进行中或等你=run、其余=灰 */
  const refTone = (done: boolean, state: string): StatusTone => (done || state === 'done' ? 'ok' : state === 'in_progress' || state === 'waiting' ? 'run' : 'idle')
  const waitHint = t.status === 'waiting' ? WAIT_HINT[t.waiting_kind] : undefined
  const waitText = t.waiting_kind === 'decision' && planAwaiting ? '编排者给出了路线图，等你确认或打回' : waitHint?.text ?? ''
  // 父任务的「等你」来自子任务上卷：等的是哪个子任务以节点实时状态为准（父任务的状态记录只在上卷转移时写，
  // 会停留在早先那个子任务上）；此时头等动作＝直达该子任务，而不是打开编排器自己的会话
  const waitingNodes = stageGroups.flatMap((g) => g.nodes ?? []).filter((n) => n.state === 'waiting' || n.state === 'blocked')
  const childWaiting = hasStages && t.status === 'waiting' && t.waiting_kind !== 'deliverable' && !planAwaiting && waitingNodes.length > 0
  const waitingLabel = waitingNodes
    .map((n) => `${n.title}${n.state === 'blocked' ? '（受阻）' : n.task?.waiting_kind ? `（${WAITING_LABEL[n.task.waiting_kind] ?? n.task.waiting_kind}）` : ''}`)
    .join('、')
  const waitingTarget = waitingNodes.find((n) => n.task)?.task?.id
  const facts: { label: string; value: string }[] = [
    { label: '负责人', value: assigneeLabel },
    { label: '工程', value: engName },
    ...(t.parent_id ? [{ label: '所属阶段', value: `阶段 ${t.stage_no}` }] : []),
    ...(skillId ? [{ label: '工作流技能', value: skills.find((s) => s.id === skillId)?.name ?? skillId }] : []),
  ]
  // T7：选中子任务→内嵌渲染子任务详情（复用任务详情，带返回父任务）
  if (subTaskId) {
    return (
      <TaskDetail
        taskId={subTaskId}
        agents={agents}
        engineerings={engineerings}
        projects={projects}
        skills={skills}
        dataVersion={dataVersion}
        launchTask={launchTask}
        onChanged={onChanged}
        onDeleted={() => { setSubTaskId(null); onChanged() }}
        parentTaskId={taskId}
        onBackParent={() => setSubTaskId(null)}
      />
    )
  }
  /** 状态主动作（任务卡头部，随状态只留当前能做的）：启动／停止／确认完成＋打回／重试／去答复·去审批／查看路线图 */
  const primaryOps = (
    <>
      {t.status === 'todo' && (
        <Button type="primary" icon={<PlayCircleOutlined />} data-testid="task-detail-start" onClick={() => { launchTask(t.id); refresh() }}>启动</Button>
      )}
      {t.status === 'in_progress' && (
        <Button icon={<StopOutlined />} data-testid="task-detail-stop" onClick={() => doAction(() => api.stopTask(t.id), '已请求停止')}>停止</Button>
      )}
      {t.status === 'waiting' && t.waiting_kind === 'deliverable' && (
        <>
          <Button type="primary" icon={<CheckOutlined />} data-testid="task-detail-confirm" onClick={() => doAction(() => api.confirmTask(t.id), '已完成')}>确认完成</Button>
          <Button icon={<RedoOutlined />} data-testid="task-detail-reject" onClick={() => { setRejectText(''); setRejectOpen(true) }}>打回</Button>
        </>
      )}
      {t.status === 'waiting' && t.waiting_kind === 'failed' && (
        <Button type="primary" icon={<RedoOutlined />} data-testid="task-detail-retry" onClick={() => { launchTask(t.id); refresh() }}>重试</Button>
      )}
      {childWaiting && waitingTarget && (
        <Button type="primary" icon={<ArrowRightOutlined />} data-testid="task-detail-goto" onClick={() => setSubTaskId(waitingTarget)}>去处理</Button>
      )}
      {!childWaiting && t.status === 'waiting' && (t.waiting_kind === 'question' || t.waiting_kind === 'approval') && t.conversation_id && (
        <Button type="primary" icon={<ProfileOutlined />} data-testid="task-detail-answer" onClick={() => setDrawerOpen(true)}>
          {t.waiting_kind === 'question' ? '去答复' : '去审批'}
        </Button>
      )}
      {planAwaiting && (
        <Button type="primary" icon={<PartitionOutlined />} data-testid="task-detail-plan" onClick={() => sideRef.current?.scrollTo({ top: 0, behavior: 'smooth' })}>查看路线图</Button>
      )}
    </>
  )
  return (
    <div className="task-detail" data-testid="task-detail">
      <Splitter className="sidebar-splitter task-detail-split" onResizeEnd={card.onResizeEnd}>
        <Splitter.Panel defaultSize={card.defaultSize} min={card.min} max={card.max}>
          {/* 左：任务卡——头部固定（状态＋主动作／标题／要点／等你提示），正文按分区滚动。
              T7：父任务在正文挂阶段步进；子任务带「返回父任务」。宽度可拖拽（记忆） */}
          <div className="task-pane-card task-card">
            <div className="task-card-head">
              {parentTaskId && (
                <Button type="link" size="small" className="task-back" icon={<ArrowLeftOutlined />} onClick={onBackParent} data-testid="task-back-parent">
                  返回父任务
                </Button>
              )}
              <div className="task-card-status-row">
                <span className="task-card-tags">
                  <span data-testid="task-status-tag">
                    <StatusTag tone={STATUS_TONE[t.status]}>
                      {STATUS_LABEL[t.status]}{t.status === 'waiting' && t.waiting_kind ? `·${WAITING_LABEL[t.waiting_kind]}` : ''}
                    </StatusTag>
                  </span>
                  {t.parent_id ? <TypeTag>子任务</TypeTag> : hasStages ? <TypeTag>父任务</TypeTag> : null}
                  {t.confirm_mode === 'auto' && <TypeTag>问一句 · 免确认</TypeTag>}
                </span>
                <span className="task-card-ops">{primaryOps}</span>
              </div>
              <h2 className="task-card-title">{t.title}</h2>
              <div className="task-facts">
                {facts.map((f) => (
                  <div key={f.label} className="task-fact" title={f.value}>
                    <span className="task-fact-k">{f.label}</span>
                    <span className="task-fact-v">{f.value}</span>
                  </div>
                ))}
              </div>
              <div className="task-card-time">
                创建于 {stamp(t.created_at)}
                {t.done_at ? ` · 完成于 ${stamp(t.done_at)}` : t.cancelled_at ? ` · 取消于 ${stamp(t.cancelled_at)}` : ''}
              </div>
              {waitHint && (
                <div className={`task-wait is-${waitHint.tone}`} data-testid="task-wait-hint">
                  <span className="task-wait-icon">{waitHint.icon}</span>
                  <span className="task-wait-text">
                    <b>{childWaiting ? '子任务等你' : WAITING_LABEL[t.waiting_kind] ?? '等你处理'}</b>
                    <span className="task-wait-why">{childWaiting ? waitingLabel : waitText}</span>
                    {!childWaiting && waitReason && <span className="task-wait-reason">最近记录：{waitReason}</span>}
                  </span>
                </div>
              )}
            </div>
            <div className="task-card-body">
              <section className="task-sec">
                <SectionHeader size="small" title="目标" />
                {t.description ? (
                  <Typography.Paragraph
                    key={taskId}
                    className="task-desc"
                    ellipsis={{ rows: 6, expandable: 'collapsible', symbol: (expanded) => (expanded ? '收起' : '展开全文') }}
                  >
                    {t.description}
                  </Typography.Paragraph>
                ) : (
                  <div className="task-empty-line">未填写目标描述</div>
                )}
              </section>

              <section className="task-sec">
                <SectionHeader
                  size="small"
                  title="验收标准"
                  count={t.acceptance.length > 0 ? `${t.acceptance.length} 条` : undefined}
                  hint={verified ? '已随任务确认' : t.status === 'done' ? '免确认自动了结' : undefined}
                />
                {t.acceptance.length === 0 ? (
                  <div className="task-empty-line">未设验收标准</div>
                ) : (
                  <ul className="task-check" data-testid="task-acceptance">
                    {t.acceptance.map((a, i) => (
                      <li key={i} className={`task-check-item${verified ? ' is-done' : ''}`}>
                        <span className="task-check-mark">{verified ? <CheckOutlined /> : i + 1}</span>
                        <span className="task-check-text">{a}</span>
                      </li>
                    ))}
                  </ul>
                )}
              </section>

              {/* T7 阶段步进（父任务）：路线图落实情况——已了结阶段默认收起，受阻节点在此处置 */}
              {hasStages && (
                <section className="task-sec">
                  <SectionHeader size="small" title="阶段进展" />
                  <StageStrip plan={t.plan ?? null} groups={stageGroups} currentStageNo={t.stage_no} onOpenTask={setSubTaskId}
                    onResolve={(nodeId, action) => doAction(() => api.taskPlanNodeResolve(t.id, nodeId, action), action === 'skip' ? '已跳过' : '已启动')} />
                </section>
              )}

              {/* REQ-654/655：子任务的依赖与生效上游（已完成上游的交付摘要随运行注入简报） */}
              {(deps.length > 0 || upstream.length > 0) && (
                <section className="task-sec">
                  <SectionHeader size="small" title="依赖与上游" />
                  <div className="task-kv">
                    {deps.length > 0 && (
                      <div className="task-kv-row">
                        <span className="task-kv-k"><PartitionOutlined />依赖</span>
                        <span className="task-kv-v task-chips" data-testid="task-node-deps">
                          {deps.map((d) => (
                            <StatusTag key={d.id} tone={refTone(d.done, d.state)}>
                              {d.title}{d.done ? '' : ` · ${NODE_STATE_LABEL[d.state] ?? d.state}`}
                            </StatusTag>
                          ))}
                        </span>
                      </div>
                    )}
                    {upstream.length > 0 && (
                      <div className="task-kv-row">
                        <span className="task-kv-k"><PartitionOutlined />上游</span>
                        <span className="task-kv-v task-chips" data-testid="task-upstream">
                          {upstream.map((u) => (
                            <StatusTag key={u.node_id} tone={refTone(false, u.state)}>
                              {u.title}{u.state === 'done' ? '' : ` · ${NODE_STATE_LABEL[u.state] ?? u.state}`}
                            </StatusTag>
                          ))}
                          {upstream.some((u) => u.state === 'done') && <span className="task-kv-note">已完成上游的交付摘要随运行注入简报</span>}
                        </span>
                      </div>
                    )}
                  </div>
                </section>
              )}

              <section className="task-sec">
                <SectionHeader size="small" title="执行上下文" hint="本次运行实际生效的环境" />
                <div className="task-kv" data-testid="task-context">
                  <div className="task-kv-row">
                    <span className="task-kv-k"><FolderOutlined />生效目录</span>
                    <span className="task-kv-v">
                      {detail.context.work_dir_effective ? (
                        <Typography.Text className="task-kv-mono" copyable={{ text: detail.context.work_dir_effective }}>{detail.context.work_dir_effective}</Typography.Text>
                      ) : '（智能体默认目录）'}
                    </span>
                  </div>
                  {detail.context.work_dir && detail.context.work_dir !== detail.context.work_dir_effective && (
                    <div className="task-kv-row">
                      <span className="task-kv-k"><FolderOpenOutlined />任务目录</span>
                      <span className="task-kv-v">
                        <Typography.Text className="task-kv-mono" copyable={{ text: detail.context.work_dir }}>{detail.context.work_dir}</Typography.Text>
                      </span>
                    </div>
                  )}
                  <div className="task-kv-row">
                    <span className="task-kv-k"><HistoryOutlined />记忆作用域</span>
                    <span className="task-kv-v">{detail.context.memory_scope === 'engineering' ? `工程《${engName}》` : '无'}</span>
                  </div>
                  {/* REQ-673：跳转到本任务实际执行的会话界面——团队任务→项目页、智能体任务→智能体页
                      （AgentsPage 消费 focus.conv 选中该会话+归属智能体；不落工程页——任务工作台
                      不消费会话焦点）。未启动无绑定会话时不显示 */}
                  {detail.conversation && (
                    <div className="task-kv-row" data-testid="task-goto-conv">
                      <span className="task-kv-k"><LinkOutlined />执行会话</span>
                      <span className="task-kv-v">
                        <Button
                          size="small"
                          type="link"
                          style={{ padding: 0, fontSize: 'var(--oa-fs-caption)' }}
                          onClick={() => {
                            const c = detail.conversation!
                            gotoConversation({ id: c.id, scope: c.scope, project_id: c.project_id })
                          }}
                        >
                          打开任务会话（{detail.conversation.scope === 'project' ? '项目页' : '智能体页'}）
                        </Button>
                      </span>
                    </div>
                  )}
                  {detail.context.engineering && (
                    <div className="task-kv-row">
                      <span className="task-kv-k"><ReadOutlined />知识库/方案</span>
                      <span className="task-kv-v" title={`${refLabel(detail.context.engineering.default_kb_id, names.kb)} / ${refLabel(detail.context.engineering.default_profile_id, names.profile)}`}>
                        {refLabel(detail.context.engineering.default_kb_id, names.kb)} / {refLabel(detail.context.engineering.default_profile_id, names.profile)}
                      </span>
                    </div>
                  )}
                  {t.assignee_type === 'project' && (
                    <div className="task-kv-note">执行环境来自团队《{projectName(t.assignee_id)}》（成员/协调者/项目绑定目录；项目归属工程则继承其默认值）</div>
                  )}
                </div>
              </section>
            </div>
          </div>
        </Splitter.Panel>
        <Splitter.Panel min={320}>
          {/* 右：时间线（124 号 §4.4 四类条目：运行卡/评论/状态记录/交付卡——REQ-639）；
              REQ-657-2230：有子任务的父任务可切到「过程」视图（全家事件合并＋聚合指标＋回放导出）。
              路线图预览卡（等你裁决）置顶——两种视图下都显示，不被默认页签挡住 */}
          <div className="task-pane-card task-side" ref={sideRef} data-testid="task-timeline">
            <div className="task-pane-head">
              {processable ? (
                <Segmented
                  className="task-pane-switch"
                  data-testid="task-pane-switch"
                  value={pane}
                  onChange={(v) => setPane(v as 'timeline' | 'process')}
                  options={[
                    {
                      label: <span className="task-pane-switch-opt"><ClockCircleOutlined />时间线</span>,
                      value: 'timeline',
                    },
                    {
                      label: (
                        <span className="task-pane-switch-opt">
                          <DeploymentUnitOutlined />过程
                          {waitCount > 0 && <Badge count={waitCount} size="small" style={{ marginInlineStart: 6 }} />}
                        </span>
                      ),
                      value: 'process',
                    },
                  ]}
                />
              ) : (
                <Typography.Text strong style={{ fontSize: 'var(--oa-fs-caption)' }}>时间线</Typography.Text>
              )}
            </div>
            {planAwaiting && t.plan && (
              <PlanPreviewCard
                taskId={t.id}
                plan={t.plan}
                agents={agents}
                projects={projects}
                engineeringId={t.engineering_id}
                parentWorkDir={t.work_dir || detail.context.work_dir_effective}
                onDone={refresh}
              />
            )}
            {pane === 'process' && processable ? (
              <TaskProcessView
                taskId={t.id}
                title={t.title}
                agents={agents}
                projects={projects}
                dataVersion={dataVersion}
                onOpenTask={setSubTaskId}
              />
            ) : (
              <>
                {timeline.length === 0 ? (
                  <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)', display: 'block', marginTop: 8 }}>
                    暂无记录——启动任务后这里会记录每次运行与状态变化。
                  </Typography.Text>
                ) : (
                  <ul className="task-tl">
                    {(() => {
                      const nodes: JSX.Element[] = []
                      let prevDate = ''
                      tlBlocks.forEach((b, bi) => {
                        const rep = b.kind === 'round' ? (b.run ?? b.items[0]) : b.item
                        const d = (rep?.created_at || '').slice(0, 10)
                        if (d && d !== prevDate) {
                          nodes.push(<li key={`d-${bi}`} className="task-tl-date">{tlDateLabel(d)}</li>)
                          prevDate = d
                        }
                        if (b.kind === 'single') {
                          nodes.push(
                            <li key={b.key} className={`task-tl-item is-${b.item.kind}${b.item.kind === 'status' && b.item.status ? ` ${TL_DOT[b.item.status.to_status] ?? 'dot-go'}` : ''}`}>
                              <span className="task-tl-dot" />
                              {renderTlEntry(b.item)}
                            </li>
                          )
                          return
                        }
                        const run = b.run?.run
                        nodes.push(
                          <li key={b.key} className="task-tl-round">
                            <span className="task-tl-dot dot-runbig" />
                            <div className="task-tl-round-box">
                              <div className="task-tl-head" data-testid={`timeline-run-${b.runId}`}>
                                <Tag color="processing" style={{ margin: 0, fontSize: 'var(--oa-fs-caption)' }}>第 {b.no} 轮</Tag>
                                {run ? (
                                  <span className="task-tl-title">
                                    {RUN_REASON_LABEL[run.reason ?? ''] ?? run.reason ?? '运行'}
                                    {typeof run.elapsed_ms === 'number' && run.elapsed_ms > 0 ? ` · ${run.elapsed_ms >= 1000 ? `${(run.elapsed_ms / 1000).toFixed(1)}s` : `${run.elapsed_ms}ms`}` : ''}
                                    {typeof run.total_tokens === 'number' && run.total_tokens > 0 ? ` · ${run.total_tokens} tokens` : ''}
                                  </span>
                                ) : (
                                  <span className="task-tl-title">本轮运行 · {b.items.length} 条记录</span>
                                )}
                              </div>
                              <div className="task-tl-round-meta">
                                run {b.runId.slice(0, 8)}
                                {run?.started_at ? ` · ${run.started_at.slice(0, 19).replace('T', ' ')}` : ''}
                              </div>
                              {(run?.members ?? []).length > 0 && (
                                <div className="task-tl-round-meta" data-testid={`timeline-members-${b.runId}`}>
                                  成员分工：{(run?.members ?? []).map((m) => `${m.agent} ${m.total_tokens}t`).join(' · ')}
                                </div>
                              )}
                              {b.items.length > 0 && (
                                <ul className="task-tl-sub">
                                  {b.items.map((c) => (
                                    <li key={c.kind + c.id} className={`task-tl-subitem is-${c.kind}${c.kind === 'status' && c.status ? ` ${TL_DOT[c.status.to_status] ?? 'dot-go'}` : ''}`}>
                                      <span className="task-tl-dot" />
                                      {renderTlEntry(c)}
                                    </li>
                                  ))}
                                </ul>
                              )}
                            </div>
                          </li>
                        )
                      })
                      return nodes
                    })()}
                  </ul>
                )}
              </>
            )}
          </div>
        </Splitter.Panel>
      </Splitter>

      {/* 底部操作栏：次要动作（展开过程／取消／删除／沉淀）＋评论框（「触发运行」开关——124 号 §6）；
          随状态的主动作在任务卡头部 */}
      <div className="task-bar" data-testid="task-comment-bar">
        <div className="task-bar-ops">
          {t.conversation_id && (
            <Button type="text" icon={<ProfileOutlined />} data-testid="task-detail-process" onClick={() => setDrawerOpen(true)}>展开过程</Button>
          )}
          {open && (
            <Button type="text" onClick={() => doAction(() => api.cancelTask(t.id), '已取消')}>取消任务</Button>
          )}
          {!open && (
            <Button type="text" danger icon={<DeleteOutlined />} onClick={() => doAction(async () => { await api.deleteTask(t.id); onDeleted() })}>删除</Button>
          )}
          {!t.parent_id && t.plan?.split && t.status === 'done' && (
            <Button type="text" icon={<RedoOutlined />} loading={distilling}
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
        <Input
          className="task-bar-input"
          placeholder={t.status === 'in_progress' ? '插话（运行中＝安全点接续）…' : '评论或补充要求…'}
          value={comment}
          onChange={(e) => setComment(e.target.value)}
          onPressEnter={sendComment}
          disabled={t.status === 'done' || t.status === 'cancelled'}
          data-testid="task-comment-input"
        />
        <Tooltip title="开启后发送评论会触发一次运行（运行中＝插话接续；否则发起新运行）；关闭=只留评论">
          <span className="task-bar-trigger">
            <Switch size="small" checked={trigger} onChange={setTrigger} data-testid="task-comment-trigger" /> 触发运行
          </span>
        </Tooltip>
        <Button type="primary" loading={sending} disabled={!comment.trim() || t.status === 'done' || t.status === 'cancelled'} onClick={sendComment} data-testid="task-comment-send">发送</Button>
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

function EngineeringModal({ onClose, onCreated, engineerings, projects }: { onClose: () => void; onCreated: (id: string) => void; engineerings: Engineering[]; projects: Project[] }) {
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
      // 快照继承：复制起点把源工程四默认落新工程自身列（改动不回传；空值=未设置同既有零值语义）
      const payload: Partial<Engineering> = { name: v.name, description: v.description ?? '' }
      if (origin === 'copy' && source) {
        payload.default_kb_id = source.default_kb_id || ''
        payload.default_profile_id = source.default_profile_id || ''
        payload.default_agent_id = source.default_agent_id || ''
        // REQ-661-4ae7：默认团队随快照复制；源值已悬空（团队被删）则不带走——新指派必须指向存在的项目
        payload.default_project_id = projects.some((p) => p.id === source.default_project_id) ? source.default_project_id : ''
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
              {source.default_project_id && (
                <div data-testid="eng-wizard-preview-team">
                  · 默认团队：{projects.find((p) => p.id === source.default_project_id)?.name ?? '（源值已失效——团队被删，不带走）'}
                </div>
              )}
              {source.default_kb_id === '' && source.default_profile_id === '' && source.default_agent_id === '' && source.default_project_id === '' && (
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
