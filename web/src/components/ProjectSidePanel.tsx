import { useEffect, useState } from 'react'
import type { MouseEvent as ReactMouseEvent } from 'react'
import type { ReactNode } from 'react'
import { Button, Checkbox, Divider, Empty, Form, Input, Popconfirm, Select, Space, Spin, Tag, Tooltip, Typography } from 'antd'
import {
  BranchesOutlined,
  CarryOutOutlined,
  DiffOutlined,
  DoubleLeftOutlined,
  DoubleRightOutlined,
  FileOutlined,
  FolderOpenOutlined,
  FolderOutlined,
  InfoCircleOutlined,
  LeftOutlined,
  ReloadOutlined,
  SettingOutlined,
  TeamOutlined,
} from '@ant-design/icons'
import { api } from '../api/client'
import { gotoTask } from '../lib/deepLink' // REQ-663-e3c5/M473-e3c5：被派任务行深链工程任务详情
import { projectFullPayload } from '../api/payload' // REQ-400①③：单源载荷构造器
import CollabTopology from './CollabTopology'
import AIOptimizeButton from './AIOptimizeButton'
import SaveToNotebookModal from './SaveToNotebookModal'
import type { Agent, DirValidation, GitBranch, GitCommit, GitFileChange, GitWorkingFile, Project, ProjectDirEntry, Engineering, Task, TaskStatus } from '../api/types'
import DirCheckResult from './DirCheckResult'
import RelationConsequenceBlock from './RelationConsequenceBlock'
import { RELATION_SENTENCE } from '../lib/relations' // REQ-617-87d8/M425-87d8 R4（121 号 §4.4 正式关系句单源——转发源区落点）
import { useUI } from '../store/ui'

// REQ-663-e3c5/M473-e3c5：tasks＝「被派任务」视图（本项目作为负责人被工程派的任务）
export type PanelView = 'files' | 'git' | 'config' | 'collab' | 'tasks'

/** 侧边栏小节标题（左对齐小标题；窄面板收紧边距；REQ-622-9268/M432-9268：hint 说明语收悬停 Tooltip 图标） */
function Section({ children, first, hint }: { children: ReactNode; first?: boolean; hint?: string }) {
  return (
    <Divider titlePlacement="left" plain style={{ margin: first ? '0 0 12px' : '4px 0 12px' }}>
      {children}
      {hint != null && (
        <Tooltip title={hint}>
          <InfoCircleOutlined style={{ marginLeft: 4, color: 'var(--oa-fg-3)', fontSize: 'var(--oa-fs-caption)' }} />
        </Tooltip>
      )}
    </Divider>
  )
}

/** 项目成员选中态（与 ProjectModal 一致：默认 member，coordinator 覆盖） */
function initMembers(project: Project): Record<string, 'coordinator' | 'member'> {
  const init: Record<string, 'coordinator' | 'member'> = {}
  for (const id of project.agent_ids) init[id] = 'member'
  if (project.coordinator) init[project.coordinator] = 'coordinator'
  return init
}

const COLLAB_OPTIONS = [
  { value: 'agent_as_tool', label: 'agent_as_tool（主智能体调度）' },
  { value: 'transfer', label: 'transfer（路由移交）' },
  { value: 'single', label: 'single（单智能体）' },
]
const WORKFLOW_OPTIONS = [
  { value: 'free', label: 'free（自由协作）' },
  { value: 'sequential', label: 'sequential（顺序）' },
  { value: 'parallel', label: 'parallel（并行）' },
  { value: 'loop', label: 'loop（循环）' },
  { value: 'plan_execute', label: 'plan_execute（计划执行·已冻结）' }, // REQ-567：演进终点被 dag 取代
  { value: 'dag', label: 'dag（DAG 计划·随 REQ-552 交付）' }, // REQ-567/M374：第 6 值
]

/** 单文件预览体积上限（与后端 dir-file ≤1MB 对齐） */
const LARGE_FILE = 1_000_000

// REQ-21803/M49：项目侧板拖拽宽度（与 AgentSidePanel REQ-189 对称；记忆 key eino.projpanel.width）
const PROJ_PANEL_WIDTH_KEY = 'eino.projpanel.width'
const PROJ_PANEL_DEFAULT = 364
const PROJ_PANEL_MIN = 320
const PROJ_PANEL_MAX = 720
// REQ-21705/M48：activity bar 竖条态宽度（默认收缩为一竖行按钮常驻右侧）
const PANEL_BAR_WIDTH = 44

function fmtSize(n?: number): string {
  if (typeof n !== 'number' || n < 0) return ''
  if (n < 1024) return `${n} B`
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`
  return `${(n / 1024 / 1024).toFixed(1)} MB`
}

/** git 状态标注（REQ-489：彩色 Tag 灰字化——常规状态中性灰字，仅冲突/错误留色；兼容 porcelain 单字母与语义词） */
function gitStatusTag(s?: string | null) {
  if (!s) return null
  const k = s.toLowerCase()
  const map: Record<string, { text: string; danger?: boolean }> = {
    modified: { text: '修改' },
    m: { text: '修改' },
    added: { text: '新增' },
    a: { text: '新增' },
    untracked: { text: '未跟踪' },
    '??': { text: '未跟踪' },
    deleted: { text: '删除' },
    d: { text: '删除' },
    conflict: { text: '冲突', danger: true },
    both: { text: '冲突', danger: true },
  }
  const hit = map[k] ?? { text: s }
  return hit.danger ? (
    <Tag color="red" style={{ margin: 0 }}>
      {hit.text}
    </Tag>
  ) : (
    <span style={{ fontSize: 'var(--oa-fs-caption)', color: 'var(--oa-fg-3)' }}>{hit.text}</span>
  )
}

/**
 * 项目右侧侧边栏（REQ-102，§VSCode activity bar 范式）：
 * 左侧 44px 小图标条（文件 / Git / 配置，常驻）+ 右侧视图区（展开宽度 320~720 可拖拽记忆）。
 * 由 ProjectsPage 渲染为内容区 flex 兄弟节点；REQ-237：面板常驻挂载（竖条对齐 REQ-217⑤
 * 「常驻右侧」定案），open 仅控制展开/收缩，ChatWindow 头部提供同源开合入口。
 */
export default function ProjectSidePanel({
  project,
  agents,
  tasks,
  open,
  view,
  onViewChange,
  onOpenChange,
  onChanged,
}: {
  project: Project
  agents: Agent[]
  /** REQ-663-e3c5/M473-e3c5：全部任务清单（项目页一次拉取传入——「任务」视图按负责人＝本项目过滤，免逐视图请求） */
  tasks: Task[]
  /** 展开态（true=内容面板，false=竖条）；面板常驻挂载（REQ-237） */
  open: boolean
  view: PanelView
  onViewChange: (v: PanelView) => void
  /** 展开态变化（竖条点入口展开=true、再点收起=false）；与 ChatWindow 头部收放按钮同源 */
  onOpenChange?: (open: boolean) => void
  onChanged?: () => void
}) {
  // REQ-21803/M49：拖拽宽度（clamp 320~720 + localStorage 记忆 + 双击复位）
  const [panelWidth, setPanelWidth] = useState(() => {
    const saved = Number(localStorage.getItem(PROJ_PANEL_WIDTH_KEY))
    return saved >= PROJ_PANEL_MIN && saved <= PROJ_PANEL_MAX ? saved : PROJ_PANEL_DEFAULT
  })
  const startResize = (e: ReactMouseEvent) => {
    e.preventDefault()
    const startX = e.clientX
    const startW = panelWidth
    const onMove = (ev: MouseEvent) => {
      const w = Math.min(PROJ_PANEL_MAX, Math.max(PROJ_PANEL_MIN, startW + (startX - ev.clientX)))
      setPanelWidth(w)
    }
    const onUp = () => {
      window.removeEventListener('mousemove', onMove)
      window.removeEventListener('mouseup', onUp)
      setPanelWidth((w) => {
        localStorage.setItem(PROJ_PANEL_WIDTH_KEY, String(w))
        return w
      })
    }
    window.addEventListener('mousemove', onMove)
    window.addEventListener('mouseup', onUp)
  }
  // REQ-21705/M48：默认收缩为一竖行按钮常驻右侧；点击按钮展开、再点同一按钮收起
  const [collapsed, setCollapsed] = useState(true)
  // REQ-237：常驻挂载后 open=展开态权威（头部收放按钮/竖条入口双向同步）
  useEffect(() => {
    setCollapsed(!open)
  }, [open])
  const switchView = (v: PanelView) => {
    if (v === view && !collapsed) {
      setCollapsed(true)
      onOpenChange?.(false)
      return
    }
    onViewChange(v)
    if (collapsed) onOpenChange?.(true)
    setCollapsed(false)
  }
  return (
    <aside className="proj-panel" style={{ width: collapsed ? PANEL_BAR_WIDTH : panelWidth }}>
      {!collapsed && (
        <div
          className="proj-panel-resizer"
          role="separator"
          aria-label="拖拽调整侧边栏宽度"
          aria-orientation="vertical"
          onMouseDown={(e) => startResize(e)}
          onDoubleClick={() => { setPanelWidth(PROJ_PANEL_DEFAULT); localStorage.setItem(PROJ_PANEL_WIDTH_KEY, String(PROJ_PANEL_DEFAULT)) }}
        />
      )}
      <div className="proj-panel-bar" role="tablist" aria-label="项目侧边栏视图">
        <Tooltip title="文件" placement="left">
          <button
            type="button"
            className={`proj-bar-btn${view === 'files' && !collapsed ? ' active' : ''}`}
            aria-label="文件"
            aria-selected={view === 'files' && !collapsed}
            role="tab"
            onClick={() => switchView('files')}
          >
            <FolderOutlined />
          </button>
        </Tooltip>
        <Tooltip title="Git" placement="left">
          <button
            type="button"
            className={`proj-bar-btn${view === 'git' && !collapsed ? ' active' : ''}`}
            aria-label="Git"
            aria-selected={view === 'git' && !collapsed}
            role="tab"
            onClick={() => switchView('git')}
          >
            <BranchesOutlined />
          </button>
        </Tooltip>
        {/* REQ-240 前端优化②：智能体协作配置自「配置」视图提出，与配置同级 */}
        <Tooltip title="智能体协作" placement="left">
          <button
            type="button"
            className={`proj-bar-btn${view === 'collab' && !collapsed ? ' active' : ''}`}
            aria-label="智能体协作"
            aria-selected={view === 'collab' && !collapsed}
            role="tab"
            onClick={() => switchView('collab')}
          >
            <TeamOutlined />
          </button>
        </Tooltip>
        <Tooltip title="配置" placement="left">
          <button
            type="button"
            className={`proj-bar-btn${view === 'config' && !collapsed ? ' active' : ''}`}
            aria-label="配置"
            aria-selected={view === 'config' && !collapsed}
            role="tab"
            onClick={() => switchView('config')}
          >
            <SettingOutlined />
          </button>
        </Tooltip>
        {/* REQ-663-e3c5/M473-e3c5：被派任务视图——本项目作为负责人被工程派的任务（含未启动），点击深链工程任务详情 */}
        <Tooltip title="任务" placement="left">
          <button
            type="button"
            className={`proj-bar-btn${view === 'tasks' && !collapsed ? ' active' : ''}`}
            aria-label="任务"
            aria-selected={view === 'tasks' && !collapsed}
            role="tab"
            onClick={() => switchView('tasks')}
            data-testid="proj-panel-tasks-btn"
          >
            <CarryOutOutlined />
          </button>
        </Tooltip>
        <span className="proj-bar-spacer" />
        {/* REQ-237：竖条常驻后无「关闭」态——展开/收起即开合（原「关闭侧边栏」按钮退役，与收起语义重复） */}
        <Tooltip title={collapsed ? '展开侧边栏' : '收起为竖条'} placement="left">
          <button
            type="button"
            className="proj-bar-btn"
            aria-label={collapsed ? '展开侧边栏' : '收起为竖条'}
            onClick={() => {
              if (collapsed) {
                onOpenChange?.(true)
                setCollapsed(false)
              } else {
                switchView(view)
              }
            }}
          >
            {/* REQ-326 迭代三：图标方向修复（与 AgentSidePanel 同批）——侧板居右，展开=向左铺开（«）、收起=向右收拢（»） */}
            {collapsed ? <DoubleLeftOutlined /> : <DoubleRightOutlined />}
          </button>
        </Tooltip>
      </div>

      {!collapsed && (
        <div className="proj-panel-view">
          {view === 'files' && <FilesView project={project} onOpenConfig={() => onViewChange('config')} />}
          {view === 'git' && <GitView project={project} />}
          {view === 'config' && <ConfigView project={project} onChanged={onChanged} />}
          {view === 'collab' && <CollabView project={project} agents={agents} onChanged={onChanged} />}
          {view === 'tasks' && <TasksView project={project} tasks={tasks} />}
        </div>
      )}
    </aside>
  )
}

/** 任务状态呈现（被派任务行）：色点＋文字，与工程看板 StatusTag 同语义 */
const ASSIGNED_STATUS: Record<TaskStatus, { label: string; tone: string }> = {
  todo: { label: '待开始', tone: 'var(--oa-fg-3)' },
  in_progress: { label: '进行中', tone: 'var(--oa-accent)' },
  waiting: { label: '等你', tone: 'var(--oa-warn)' },
  done: { label: '已完成', tone: 'var(--oa-ok)' },
  cancelled: { label: '已取消', tone: 'var(--oa-fg-3)' },
}
const ASSIGNED_WAITING: Record<string, string> = {
  question: '等回答', approval: '等审批', decision: '等裁决', deliverable: '待确认交付', failed: '运行失败',
}

/** 被派任务视图（REQ-663-e3c5/M473-e3c5）：以任务为行列出本项目作为负责人被工程派的任务——含尚未启动的
 *  （任务会话首启动才创建，只看会话列表会漏掉待开始的任务）；点击深链工程页任务详情（时间线／过程视图
 *  在那里）。执行记录本身仍在会话列表（团队任务会话＝项目会话，REQ-640 徽标互链）。 */
function TasksView({ project, tasks }: { project: Project; tasks: Task[] }) {
  const mine = tasks.filter((t) => t.assignee_type === 'project' && t.assignee_id === project.id)
  // 未完结在前（待开始/进行中/等你），了结在后；组内新的在前
  const rank: Record<string, number> = { in_progress: 0, waiting: 1, todo: 2, done: 3, cancelled: 4 }
  mine.sort((a, b) => (rank[a.status] ?? 9) - (rank[b.status] ?? 9) || b.created_at.localeCompare(a.created_at))
  return (
    <div className="proj-view-body" data-testid="proj-tasks-view">
      <Section first hint="工程把任务派给本项目时出现在这里。执行记录在会话列表里（带「任务」徽标）；任务详情、时间线与过程视图在工程页。">
        被派任务{mine.length > 0 ? `（${mine.length}）` : ''}
      </Section>
      {mine.length === 0 ? (
        <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="本项目还没有被工程派任务" />
      ) : (
        <ul className="proj-assigned">
          {mine.map((t) => {
            const st = ASSIGNED_STATUS[t.status]
            return (
              <li key={t.id}>
                <button
                  type="button"
                  className="proj-assigned-row"
                  data-testid={`proj-assigned-${t.id}`}
                  title={`${t.title}——点击到工程页打开任务`}
                  onClick={() => gotoTask(t.id)}
                >
                  <span className="proj-assigned-dot" style={{ background: st.tone }} aria-hidden="true" />
                  <span className="proj-assigned-main">
                    <span className="proj-assigned-title">{t.title}</span>
                    <span className="proj-assigned-meta">
                      <span className="proj-assigned-state">{st.label}{t.status === 'waiting' && t.waiting_kind ? `·${ASSIGNED_WAITING[t.waiting_kind] ?? t.waiting_kind}` : ''}</span>
                      {t.parent_id ? <span>子任务</span> : <span>顶层任务</span>}
                    </span>
                  </span>
                </button>
              </li>
            )
          })}
        </ul>
      )}
    </div>
  )
}

// ---------------------------------------------------------------------------
// 文件视图（REQ-102/103：目录浏览 + 文件预览 = 对话产物视图）
// ---------------------------------------------------------------------------

function FilesView({ project, onOpenConfig }: { project: Project; onOpenConfig: () => void }) {
  const bound = !!project.local_dir
  const [path, setPath] = useState('')
  const [entries, setEntries] = useState<ProjectDirEntry[]>([])
  const [loading, setLoading] = useState(false)
  const [err, setErr] = useState<string | null>(null)
  const [preview, setPreview] = useState<{ path: string; content: string } | null>(null)
  const [previewErr, setPreviewErr] = useState<string | null>(null)
  const [previewLoading, setPreviewLoading] = useState(false)
  // REQ-495②段尾项：「保存到笔记本」去向动作宿主（待保存文件 → SaveToNotebookModal 解析目标）
  const [saveTarget, setSaveTarget] = useState<{ name: string; path: string; size?: number } | null>(null)

  const load = (sub: string) => {
    setLoading(true)
    setErr(null)
    api
      .listProjectDirFiles(project.id, sub || undefined)
      .then((r) => {
        setEntries(r.entries ?? [])
        setPath(r.path ?? sub)
      })
      .catch((e: any) => {
        setEntries([])
        setErr(e?.message ?? '目录读取失败')
      })
      .finally(() => setLoading(false))
  }

  // 项目 / 绑定目录变化：重置并回到根目录
  useEffect(() => {
    setPreview(null)
    setPreviewErr(null)
    setPath('')
    if (project.local_dir) load('')
    else setEntries([])
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [project.id, project.local_dir])

  const openFile = (e: ProjectDirEntry) => {
    const rel = path ? `${path}/${e.name}` : e.name
    if (e.size > LARGE_FILE) {
      setPreview(null)
      setPreviewErr(`文件「${e.name}」超过 1MB（${fmtSize(e.size)}），请下载后查看`)
      return
    }
    setPreviewLoading(true)
    setPreviewErr(null)
    setPreview(null)
    api
      .getProjectDirFile(project.id, rel)
      .then((t) => setPreview({ path: rel, content: t }))
      .catch((e2: any) => setPreviewErr(e2?.message ?? '文件读取失败'))
      .finally(() => setPreviewLoading(false))
  }

  if (!bound) {
    return (
      <div className="proj-view-body">
        <Empty
          image={Empty.PRESENTED_IMAGE_SIMPLE}
          description={
            <span>
              未绑定本地目录
              <br />
              <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>
                绑定后，对话生成的文档（save_file）将写入此目录并在此可见。
              </Typography.Text>
            </span>
          }
        />
        <div className="proj-view-actions">
          <Button type="primary" size="small" onClick={onOpenConfig}>
            在项目配置中绑定本地目录
          </Button>
        </div>
      </div>
    )
  }

  const segs = path ? path.split('/').filter(Boolean) : []
  const sorted = [...entries].sort((a, b) => (a.is_dir === b.is_dir ? a.name.localeCompare(b.name) : a.is_dir ? -1 : 1))

  return (
    <div className="proj-view-body">
      <div className="proj-view-note">对话生成的文档将写入此目录</div>

      <div className="proj-view-toolbar">
        <span className="proj-crumbs">
          <button type="button" className="proj-crumb" onClick={() => load('')}>
            根
          </button>
          {segs.map((s, i) => (
            <span key={i} className="proj-crumb-seg">
              <span className="proj-crumb-sep">/</span>
              <button type="button" className="proj-crumb" onClick={() => load(segs.slice(0, i + 1).join('/'))}>
                {s}
              </button>
            </span>
          ))}
        </span>
        <Tooltip title="刷新">
          <Button size="small" type="text" icon={<ReloadOutlined />} loading={loading} aria-label="刷新" onClick={() => load(path)} />
        </Tooltip>
      </div>

      {err ? (
        // REQ-489：Alert 盒降盒——错误一行警示文（REQ-483 视觉语言）
        <Typography.Text type="danger" style={{ fontSize: 'var(--oa-fs-caption)', display: 'block', padding: '6px 0' }}>目录读取失败：{err}</Typography.Text>
      ) : previewLoading ? (
        <Spin size="small" />
      ) : previewErr ? (
        <>
          <div className="proj-view-toolbar">
            <Button size="small" type="text" icon={<LeftOutlined />} onClick={() => setPreviewErr(null)}>
              返回
            </Button>
          </div>
          <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)', display: 'block', padding: '6px 0' }}>无法预览：{previewErr}</Typography.Text>
        </>
      ) : preview ? (
        <>
          <div className="proj-view-toolbar">
            <Button size="small" type="text" icon={<LeftOutlined />} onClick={() => setPreview(null)}>
              返回
            </Button>
            <span className="proj-preview-path" title={preview.path}>
              {preview.path}
            </span>
          </div>
          <pre className="proj-preview">{preview.content || '（空文件）'}</pre>
        </>
      ) : (
        <ul className="proj-entries">
          {sorted.length === 0 && <li className="proj-entry-empty">（空目录）</li>}
          {sorted.map((e) => {
            const rel = path ? `${path}/${e.name}` : e.name
            return (
              <li
                key={e.name}
                className="proj-entry"
                onClick={() => (e.is_dir ? load(rel) : openFile(e))}
              >
                <span className="proj-entry-icon">{e.is_dir ? <FolderOpenOutlined /> : <FileOutlined />}</span>
                <span className="proj-entry-name" title={e.name}>
                  {e.name}
                </span>
                {gitStatusTag(e.git_status)}
                {!e.is_dir && <span className="proj-entry-size">{fmtSize(e.size)}</span>}
                {/* REQ-495②段尾项：「存笔记本」去向动作（灰字静音口径；归属工程+绑定笔记本后写入 note_page） */}
                {!e.is_dir && (
                  <Tooltip title="保存到笔记本（写入当前项目归属工程绑定的笔记本）" placement="top">
                    <Button
                      size="small"
                      type="text"
                      style={{ marginLeft: 2, color: 'var(--oa-fg-3)', fontSize: 'var(--oa-fs-caption)' }}
                      aria-label={`存笔记本 ${e.name}`}
                      data-testid={`save-notebook-${e.name}`}
                      onClick={(ev) => {
                        ev.stopPropagation()
                        setSaveTarget({ name: e.name, path: rel, size: e.size })
                      }}
                    >
                      存笔记本
                    </Button>
                  </Tooltip>
                )}
              </li>
            )
          })}
        </ul>
      )}
      {saveTarget && <SaveToNotebookModal project={project} file={saveTarget} onClose={() => setSaveTarget(null)} />}
    </div>
  )
}

// ---------------------------------------------------------------------------
// Git 视图（REQ-102 深度版：分支切换 + 提交历史时间线 + 每提交变更明细/patch + 工程变更）
// ---------------------------------------------------------------------------

/** git iso-strict 日期 → 同年 "MM-DD HH:mm"，跨年 "YY-MM-DD HH:mm" */
function fmtGitDate(iso: string): string {
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return iso
  const p = (n: number) => String(n).padStart(2, '0')
  const now = new Date()
  const hm = `${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`
  return d.getFullYear() === now.getFullYear() ? hm : `${String(d.getFullYear()).slice(2)}-${hm}`
}

/** porcelain 状态码 → Tag */
function gitCodeTag(code: string) {
  const map: Record<string, { color: string; text: string }> = {
    M: { color: 'orange', text: '改' },
    A: { color: 'green', text: '增' },
    D: { color: 'red', text: '删' },
    R: { color: 'blue', text: '移' },
    C: { color: 'blue', text: '拷' },
    '??': { color: 'default', text: '未跟踪' },
  }
  const hit = map[code] ?? { color: 'default', text: code || '—' }
  return (
    <Tag color={hit.color} style={{ margin: 0, fontSize: 'var(--oa-fs-caption)', lineHeight: '16px', padding: '0 4px' }}>
      {hit.text}
    </Tag>
  )
}

/** numstat 数字渲染：-1=二进制，undefined=无统计 */
function numStat(add?: number | null, del?: number | null) {
  const one = (v?: number | null, cls?: string) => {
    if (v === undefined || v === null) return <span className="proj-entry-size">—</span>
    if (v < 0) return <span className="proj-entry-size">二进制</span>
    return <span className={cls}>{v}</span>
  }
  return (
    <span className="git-numstat">
      {one(add, 'git-add')}
      {one(del, 'git-del')}
    </span>
  )
}

function GitView({ project }: { project: Project }) {
  const bound = !!project.local_dir
  const [branches, setBranches] = useState<GitBranch[]>([])
  const [curRef, setCurRef] = useState<string | undefined>(undefined) // undefined = 当前 HEAD
  const [commits, setCommits] = useState<GitCommit[]>([])
  const [working, setWorking] = useState<GitWorkingFile[]>([])
  const [loading, setLoading] = useState(false)
  const [err, setErr] = useState<string | null>(null)
  // 展开的提交 → 变更文件明细
  const [expanded, setExpanded] = useState<string | null>(null)
  const [files, setFiles] = useState<GitFileChange[] | null>(null)
  const [filesLoading, setFilesLoading] = useState(false)
  // patch 预览
  const [patch, setPatch] = useState<{ commit: string; path?: string; text: string } | null>(null)
  const [patchLoading, setPatchLoading] = useState(false)
  const [patchErr, setPatchErr] = useState<string | null>(null)

  const load = (ref?: string) => {
    setLoading(true)
    setErr(null)
    setExpanded(null)
    setFiles(null)
    setPatch(null)
    setPatchErr(null)
    Promise.all([api.gitBranches(project.id), api.gitLog(project.id, ref), api.gitWorking(project.id)])
      .then(([b, l, w]) => {
        setBranches(b.branches ?? [])
        setCommits(l.commits ?? [])
        setWorking(w.files ?? [])
        setCurRef(ref)
      })
      .catch((e: any) => setErr(e?.message ?? 'Git 信息读取失败'))
      .finally(() => setLoading(false))
  }

  useEffect(() => {
    setBranches([])
    setCommits([])
    setWorking([])
    setCurRef(undefined)
    if (project.local_dir) load(undefined)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [project.id, project.local_dir])

  const openCommit = (c: GitCommit) => {
    if (expanded === c.hash) {
      setExpanded(null)
      setFiles(null)
      return
    }
    setExpanded(c.hash)
    setFiles(null)
    setFilesLoading(true)
    api
      .gitCommitFiles(project.id, c.hash)
      .then((r) => setFiles(r.files ?? []))
      .catch(() => setFiles([]))
      .finally(() => setFilesLoading(false))
  }

  const openPatch = (c: GitCommit, path?: string) => {
    setPatchLoading(true)
    setPatchErr(null)
    setPatch(null)
    api
      .gitCommitPatch(project.id, c.hash, path)
      .then((t) => setPatch({ commit: c.hash, path, text: t }))
      .catch((e: any) => setPatchErr(e?.message ?? 'patch 读取失败'))
      .finally(() => setPatchLoading(false))
  }

  if (!bound) {
    return (
      <div className="proj-view-body">
        <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="未绑定本地目录；绑定后此处显示 Git 状态与提交历史" />
      </div>
    )
  }
  if (loading) {
    return (
      <div className="proj-view-body">
        <Spin size="small" />
      </div>
    )
  }
  if (err) {
    return (
      <div className="proj-view-body">
        {/* REQ-489：Alert 盒降盒——错误一行警示文 */}
        <Typography.Text type="danger" style={{ fontSize: 'var(--oa-fs-caption)', display: 'block', padding: '6px 0' }}>Git 信息读取失败：{err}</Typography.Text>
      </div>
    )
  }

  const locals = branches.filter((b) => !b.is_remote)
  const remotes = branches.filter((b) => b.is_remote)
  const current = locals.find((b) => b.current)

  // patch 预览态
  if (patch || patchErr || patchLoading) {
    const backTo = expanded
    return (
      <div className="proj-view-body">
        <div className="proj-view-toolbar">
          <Button
            size="small"
            type="text"
            icon={<LeftOutlined />}
            onClick={() => {
              setPatch(null)
              setPatchErr(null)
              void backTo
            }}
          >
            返回
          </Button>
          <span className="proj-preview-path" title={patch?.path || patch?.commit}>
            {patch?.path || '提交完整 diff'}
          </span>
        </div>
        {patchLoading ? <Spin size="small" /> : patchErr ? <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)', display: 'block', padding: '6px 0' }}>无法查看 diff：{patchErr}</Typography.Text> : <pre className="proj-preview">{patch?.text || '（空 diff）'}</pre>}
      </div>
    )
  }

  return (
    <div className="proj-view-body">
      <div className="proj-view-note">分支（点击切换提交历史范围）</div>
      <div className="git-branch-chips">
        {locals.map((b) => (
          <button key={b.name} type="button" className={`git-chip${b.current ? ' active' : ''}`} onClick={() => load(b.current ? undefined : b.name)}>
            {b.name}
            {b.current ? ' ·' : ''}
          </button>
        ))}
      </div>
      {remotes.length > 0 && (
        <div className="git-branch-chips">
          {remotes.map((b) => (
            <button key={b.name} type="button" className="git-chip remote" onClick={() => load(b.name)}>
              {b.name}
            </button>
          ))}
        </div>
      )}

      {working.length > 0 && (
        <>
          <Section>未提交变更（{working.length}）</Section>
          <ul className="git-files">
            {working.map((f) => (
              <li key={f.code + f.path} className="git-file-row">
                {gitCodeTag(f.code)}
                <span className="git-file-path" title={f.path}>
                  {f.path}
                </span>
                {numStat(f.add, f.del)}
              </li>
            ))}
          </ul>
        </>
      )}

      <Section>
        提交历史{curRef ? ` · ${curRef}` : current ? ` · ${current.name}` : ''}（{commits.length}）
      </Section>
      {commits.length === 0 ? (
        <div className="proj-entry-empty">（该分支暂无提交）</div>
      ) : (
        <ul className="git-timeline">
          {commits.map((c) => (
            <li key={c.hash} className="git-commit-row" onClick={() => openCommit(c)}>
              <span className={`git-dot${c.merge ? ' merge' : ''}`} />
              <div className="git-commit-subject" title={c.subject}>
                {c.subject}
              </div>
              <div className="git-commit-meta">
                <code>{c.short}</code> · {c.author} · {fmtGitDate(c.date)}
                {(c.refs ?? []).length > 0 && (
                  <span className="git-refs">
                    {(c.refs ?? []).map((rf) => (
                      <Tag key={rf} color={rf === 'HEAD' ? 'gold' : 'blue'} style={{ marginInlineStart: 4, fontSize: 'var(--oa-fs-caption)', lineHeight: '16px', padding: '0 4px' }}>
                        {rf}
                      </Tag>
                    ))}
                  </span>
                )}
              </div>
              {expanded === c.hash && (
                <div className="git-commit-files" onClick={(e) => e.stopPropagation()}>
                  {filesLoading ? (
                    <Spin size="small" />
                  ) : (files ?? []).length === 0 ? (
                    <div className="proj-entry-empty">（无文件变更）</div>
                  ) : (
                    <ul className="git-files">
                      {(files ?? []).map((f) => (
                        <li key={f.path} className="git-file-row clickable" title="查看 diff" onClick={() => openPatch(c, f.path)}>
                          <FileOutlined className="git-file-icon" />
                          <span className="git-file-path" title={f.path}>
                            {f.path}
                          </span>
                          {numStat(f.add, f.del)}
                        </li>
                      ))}
                    </ul>
                  )}
                  {/* REQ-489：diff 入口灰图标化（hover 提示） */}
                  <Tooltip title="查看完整 diff">
                    <Button size="small" type="text" aria-label="查看完整 diff" icon={<DiffOutlined />} onClick={() => openPatch(c)} />
                  </Tooltip>
                </div>
              )}
            </li>
          ))}
        </ul>
      )}
    </div>
  )
}

// ---------------------------------------------------------------------------
// 配置视图（REQ-103：原 ProjectModal 编辑表单迁入；仅承载容器变化，字段/校验/提交不变）
// ---------------------------------------------------------------------------

function ConfigView({ project, onChanged }: { project: Project; onChanged?: () => void }) {
  const { showToast, bumpData } = useUI()
  const [form] = Form.useForm()
  const constraintsValue = Form.useWatch('constraints', form) ?? ''
  const [saving, setSaving] = useState(false)
  const [deleting, setDeleting] = useState(false)

  // REQ-101：本地目录绑定 + 检测
  const localDir = Form.useWatch('local_dir', form)
  const [dirCheck, setDirCheck] = useState<DirValidation | null>(null)
  const [checking, setChecking] = useState(false)

  // REQ-550/M357：归属工程下拉数据源 + 即时保存（解除归属低风险不设确认）
  const [workspaces, setEngineerings] = useState<Engineering[]>([])
  const [wsLoading, setWsLoading] = useState(false)
  useEffect(() => {
    setWsLoading(true)
    api.listEngineerings().then(setEngineerings).catch(() => setEngineerings([])).finally(() => setWsLoading(false))
  }, [])
  const { showToast: showWsToast, bumpData: wsBump } = useUI()
  const changeEngineering = async (wsId: string) => {
    try {
      await api.setProjectEngineering(project.id, wsId)
      showWsToast(wsId ? '已归属工程（新会话起继承默认值）' : '已解除归属：已建会话的库/方案默认值保持不变；跨会话记忆自下轮起不再注入') // REQ-581/M396
      wsBump()
      onChanged?.()
    } catch (e: any) {
      showWsToast(e.message, 'err')
    }
  }

  useEffect(() => {
    form.setFieldsValue({
      name: project.name,
      description: project.description,
      constraints: project.constraints,
      local_dir: project.local_dir ?? '',
    })
    setDirCheck(null)
  }, [project.id, form])

  const checkDir = async () => {
    const dir = (localDir ?? '').trim()
    if (!dir) return
    setChecking(true)
    setDirCheck(null)
    try {
      setDirCheck(await api.validateProjectDir(dir))
    } catch (e: any) {
      setDirCheck({ format_ok: false, reachable: false, exists: null, is_dir: null, is_git: false, error: e?.message ?? '检测失败' })
    } finally {
      setChecking(false)
    }
  }

  // REQ-133：同机部署唤起系统目录选择对话框回填；远程部署后端 400，提示手输
  const [picking, setPicking] = useState(false)
  const pickDir = async () => {
    setPicking(true)
    try {
      const { dir } = await api.pickProjectDir()
      form.setFieldValue('local_dir', dir)
      setDirCheck(await api.validateProjectDir(dir))
    } catch (e: any) {
      showToast(e?.message ?? '目录选择不可用（远程部署请手填路径）', 'err')
    } finally {
      setPicking(false)
    }
  }

  // REQ-251：只保存本视图字段（基本信息/本地目录/项目约束）；协作模式/工作流与成员归属
  // 「智能体协作」视图——此前残留的 setProjectAgents 会以挂载时成员快照回写（陈旧覆盖），
  // 且 PUT 为整行更新、协作两字段不在本表单，按 project 现值透传防清零。
  const save = async () => {
    let v: any
    try {
      v = await form.validateFields()
    } catch {
      return
    }
    setSaving(true)
    try {
      // REQ-400①③：单源载荷（实体基座——后端新增项目字段自动透传）+ If-Match 补挂
      await api.updateProject(project.id, projectFullPayload(project, {
        name: v.name,
        description: v.description,
        constraints: v.constraints,
        local_dir: v.local_dir ?? '',
      }), project.updated_at)
      showToast('已保存')
      bumpData()
      onChanged?.()
    } catch (e: any) {
      showToast(e.message, 'err')
    } finally {
      setSaving(false)
    }
  }

  const remove = async () => {
    setDeleting(true)
    try {
      await api.deleteProject(project.id)
      showToast('已删除')
      bumpData()
      onChanged?.()
    } catch (e: any) {
      showToast(e.message, 'err')
    } finally {
      setDeleting(false)
    }
  }

  return (
    <div className="proj-view-body">
      <Form form={form} layout="vertical" requiredMark={false} size="small">
        <Section first>基本信息</Section>
        <Form.Item name="name" label="名称" className="item-inline" rules={[{ required: true, message: '名称必填' }]}>
          <Input />
        </Form.Item>
        <Form.Item name="description" label="描述">
          <Input.TextArea autoSize={{ minRows: 2, maxRows: 5 }} />
        </Form.Item>

        {/* REQ-622-9268/M432-9268：绑定授权警示收悬停 Tooltip（并入字段 tooltip；正文不占版面） */}
        <Section>本地目录（可选）</Section>
        <Form.Item
          label="本地目录"
          className="item-inline"
          tooltip="绑定即授权：绑定后项目智能体获得该目录内文件读写权限（越界强制防护、调用可审计）——请仅绑定可信目录。支持 Windows 盘符与 POSIX 路径。"
        >
          <Space.Compact style={{ width: '100%' }}>
            <Form.Item name="local_dir" noStyle>
              <Input placeholder={'如 /home/me/project 或 C:\\Users\\me\\project'} allowClear />
            </Form.Item>
            <Button onClick={checkDir} loading={checking} disabled={!(localDir ?? '').trim()}>
              检测
            </Button>
            <Button
              onClick={pickDir}
              loading={picking}
              title="唤起部署主机系统目录选择对话框（仅与浏览器同机部署可用；远程部署请手填路径）"
            >
              选目录
            </Button>
          </Space.Compact>
        </Form.Item>
        {dirCheck && <DirCheckResult result={dirCheck} />}
        {checking && !dirCheck && (
          <div className="dir-check">
            <Spin size="small" />
          </div>
        )}

        <Section>项目级约束</Section>
        <Form.Item name="constraints" label={<Space size={6}>项目级约束（统一注入成员提示词，P1）<AIOptimizeButton kind="project_constraints" value={constraintsValue} onApply={(v) => form.setFieldValue('constraints', v)} /></Space>}>
          <Input.TextArea autoSize={{ minRows: 2, maxRows: 6 }} />
        </Form.Item>

        {/* REQ-550/M357：可选归属工程（M2——归属是显式动作走专属端点即时保存，
            不并入整行 PUT；UpdateProject SQL 不写 engineering_id 列防整行保存误清归属）。
            REQ-616-aa64/M424-aa64 C3（121 号 R3）：区块标题「默认值转发源（归属工程）」+
            已归属工程名 chip 点击跳工程模块（跨模块互链）+说明句补解除归属后果（REQ-581 口径） */}
        {/* REQ-617-87d8/M425-87d8 R4（121 号 §4.4 正式关系句四点之一——转发源区先见全站唯一关系句）。
            REQ-622-9268/M432-9268：关系句+继承/解除后果说明收悬停 Tooltip（Section hint；句单源不变，呈现点收窄） */}
        <Section
          hint={`${RELATION_SENTENCE}归属后项目新建会话自动继承工程默认知识库与本体方案（写时复制）；解除归属后已建会话的库/方案默认值保持不变，跨会话记忆自下轮起不再注入。`}
        >
          默认值转发源（归属工程）
        </Section>
        {project.engineering_id && (
          <div style={{ marginBottom: 8 }}>
            <button
              type="button"
              className="proj-ws-chip"
              style={{ fontSize: 'var(--oa-fs-caption)', lineHeight: '22px', padding: '0 10px' }}
              data-testid="proj-ws-forward-chip"
              title={`默认值转发源：工程「${workspaces.find((w) => w.id === project.engineering_id)?.name ?? project.engineering_id}」——点击到工程模块查看`}
              onClick={() => {
                try {
                  sessionStorage.setItem('eino.focus.engineering', project.engineering_id!)
                } catch { /* 配额满静默 */ }
                useUI.getState().setPage('engineerings')
                window.dispatchEvent(new CustomEvent('eino:goto.engineering'))
              }}
            >
              ▦ 工程《{workspaces.find((w) => w.id === project.engineering_id)?.name ?? project.engineering_id}》
            </button>
          </div>
        )}
        <Select
          size="small"
          allowClear
          placeholder="未归属——项目独立运行"
          value={project.engineering_id || undefined}
          loading={wsLoading}
          style={{ width: '100%' }}
          data-testid="proj-workspace-select"
          options={workspaces.map((w) => ({ value: w.id, label: w.name }))}
          onChange={(v) => changeEngineering(v ?? '')}
        />
      </Form>

      <div className="proj-view-actions">
        <Button type="primary" size="small" loading={saving} onClick={save}>
          保存
        </Button>
        <Popconfirm
          title={`删除项目「${project.name}」？`}
          // REQ-615-721e/M423-721e C6（121 号 §4.2-C6/§4.4）：description 换「关系与后果」对照块——
          // 删项目=内容级联硬删，与删工程（容器脱钩）并置对照（文案单源=共享组件）
          description={<RelationConsequenceBlock kind="project" />}
          okText="删除"
          okButtonProps={{ danger: true }}
          cancelText="取消"
          onConfirm={remove}
        >
          <Button danger size="small" loading={deleting}>
            删除项目
          </Button>
        </Popconfirm>
      </div>
    </div>
  )
}


// REQ-240 前端优化②：智能体协作配置视图（协作模式/工作流/成员智能体自「配置」提出为同级入口；
// 保存走 updateProject + setProjectAgents——与配置视图同 API，字段从 project 合并避免覆盖其他配置）。
function CollabView({ project, agents, onChanged }: { project: Project; agents: Agent[]; onChanged?: () => void }) {
  const { showToast, bumpData } = useUI()
  const [collabMode, setCollabMode] = useState(project.collab_mode ?? 'agent_as_tool')
  const [workflowMode, setWorkflowMode] = useState(project.workflow_mode ?? 'free')
  const [selected, setSelected] = useState<Record<string, 'coordinator' | 'member'>>(() => initMembers(project))
  const [saving, setSaving] = useState(false)
  useEffect(() => {
    setCollabMode(project.collab_mode ?? 'agent_as_tool')
    setWorkflowMode(project.workflow_mode ?? 'free')
    setSelected(initMembers(project))
  }, [project.id])
  const save = async () => {
    const members = Object.entries(selected).map(([agent_id, role]) => ({ agent_id, role }))
    setSaving(true)
    try {
      // REQ-400①③：单源载荷——实体基座自带 name/description/constraints/local_dir，
      // 表单只覆盖其管理的协作字段
      await api.updateProject(project.id, projectFullPayload(project, {
        collab_mode: collabMode,
        workflow_mode: workflowMode,
      }), project.updated_at) // REQ-400：If-Match 乐观锁（三字段清零事故路径）
      await api.setProjectAgents(project.id, members)
      showToast('已保存')
      bumpData()
      onChanged?.()
    } catch (e: any) {
      showToast(e.message, 'err')
    } finally {
      setSaving(false)
    }
  }
  return (
    <div className="proj-view-body">
      {/* REQ-311 B1/M115：协作拓扑（静态有向图+会话回放委派计数/在栈高亮）——「发生了什么」可见性 */}
      <Section first>协作拓扑</Section>
      {/* REQ-620/M428 编辑态联动：draft 传协作视图当前编辑值——改模式/成员/主智能体后拓扑即时跟随（修复改后拓扑不变） */}
      <CollabTopology
        project={project}
        agents={agents}
        draft={{
          collabMode,
          workflowMode,
          coordinator: Object.entries(selected).find(([, r]) => r === 'coordinator')?.[0] ?? project.coordinator,
          memberIds: Object.entries(selected).filter(([, r]) => r === 'member').map(([id]) => id),
        }}
      />
      {/* REQ-622-9268/M432-9268：调度说明收悬停 Tooltip（Section hint；REQ-251 编排配置归属地不变） */}
      <Section hint="项目会话由主智能体调度：成员经 agent_as_tool（委派为工具）或 transfer（路由移交）并入运行；工作流模式控制成员执行拓扑。">协作模式</Section>
      <Form layout="vertical" requiredMark={false} size="small">
        <Form.Item label="协作模式" className="item-inline">
          <Select value={collabMode} options={COLLAB_OPTIONS} onChange={setCollabMode} />
        </Form.Item>
        {collabMode === 'transfer' && (
          // REQ-489：Alert 盒降盒——警示一行文（保留警示色；REQ-622：选择后果属即时反馈不收 tooltip）
          <Typography.Text type="warning" style={{ fontSize: 'var(--oa-fs-caption)', display: 'block', marginBottom: 8, lineHeight: 1.7 }}>
            transfer 为官方 NOT RECOMMENDED 路线（REQ-208 定案保留对照）：控制权转移后协调者失去编排权，委派韧性（错误降级/超时/可继续）仅 agent_as_tool 承载——新项目建议 agent_as_tool。
          </Typography.Text>
        )}
        {/* REQ-622-9268/M432-9268：工作流模式说明收悬停 Tooltip（随选中模式动态给出确定性拓扑口径） */}
        <Form.Item
          label="工作流模式"
          className="item-inline"
          tooltip={
            workflowMode && workflowMode !== 'free'
              ? `${{ sequential: '顺序', parallel: '并行', loop: '循环', plan_execute: '计划执行', dag: 'DAG 计划' }[workflowMode] ?? workflowMode}工作流（REQ-205/M40，Eino ADK 工作流原语）：成员即节点（主智能体首个，余按名称序）、确定性拓扑无 LLM 路由；loop 迭代上限固定 3。推荐默认仍为 free + agent_as_tool。`
              : 'free=无确定性拓扑（LLM 自主路由，默认）；选顺序/并行/循环等值后切换为确定性工作流拓扑（成员即节点）。'
          }
        >
          <Select value={workflowMode} options={WORKFLOW_OPTIONS} onChange={setWorkflowMode} />
        </Form.Item>
      </Form>
      {/* REQ-622-9268/M432-9268：委派超时指路与勾选说明合并收悬停 Tooltip（Section hint） */}
      <Section hint="勾选参与项目的成员并指定主智能体。成员单次被委派的执行超时（delegate_timeout_seconds）在各成员智能体「Loop」页配置（REQ-319 A2）——项目侧不重复提供，避免两处配置漂移。">成员智能体</Section>
      <div className="member-block">
        {agents.length === 0 && <div className="empty-hint">还没有智能体，请先到「智能体」页创建</div>}
        {agents.map((a) => (
          <div key={a.id} className="member-row">
            <Checkbox
              checked={!!selected[a.id]}
              onChange={(e) =>
                setSelected((s) => {
                  const next = { ...s }
                  if (e.target.checked) next[a.id] = 'member'
                  else delete next[a.id]
                  return next
                })
              }
            >
              {a.name}
            </Checkbox>
            {selected[a.id] && (
              <Select
                size="small"
                value={selected[a.id]}
                onChange={(v) => setSelected((s) => ({ ...s, [a.id]: v as 'coordinator' | 'member' }))}
                options={[
                  { value: 'member', label: '成员' },
                  { value: 'coordinator', label: '主智能体' },
                ]}
              />
            )}
          </div>
        ))}
      </div>
      <Button type="primary" size="small" block loading={saving} style={{ marginTop: 12 }} onClick={save}>
        保存协作配置
      </Button>
    </div>
  )
}
