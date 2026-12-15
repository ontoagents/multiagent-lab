import { useEffect, useMemo, useState } from 'react'
import { Button, Input } from 'antd'
import {
  PlusOutlined,
  AppstoreOutlined,
  DeleteOutlined,
  EditOutlined,
  DownOutlined,
  EllipsisOutlined,
  MessageOutlined,
  RightOutlined,
  SearchOutlined,
} from '@ant-design/icons'
import { Conversations } from '@ant-design/x'
import { api } from '../api/client'
import EmptyGuide from './EmptyGuide'
import LoadErrorAlert from './LoadErrorAlert'
import type { Agent, Conversation, Project, Task, Engineering } from '../api/types'
import { useUI } from '../store/ui'
import { confirmAction } from '../lib/antd'
import { CollapsedRail, SidebarCollapseButton, useSidebarCollapse } from '../lib/sidebar'
import { getRecent, pushRecent, RECENT_EVENT, type RecentKind } from '../lib/recent' // REQ-616-aa64/M424-aa64 A7（121 号 R3）
import { gotoConversation, gotoTask } from '../lib/deepLink' // REQ-616-aa64/M424-aa64 D1（121 号 R3）：跨模块命中分流打开；REQ-640 任务徽标跳任务
import { RELATION_SENTENCE } from '../lib/relations' // REQ-617-87d8/M425-87d8 R4（121 号 §4.4 正式关系句单源——两模块空态落点；新句随 REQ-641 语义收口）
import NameModal from './NameModal'

interface TreeNode {
  key: string
  name: string
  logo?: string
  backend?: string
  builtin?: boolean // REQ-186：内置助手（置顶分区、内置徽标、无配置入口）
  convs: Conversation[]
  /** REQ-638-cf06/M446-cf06 工程节点（仅 engineering 模式置位）：未完结顶层任务子树＋任务计数徽标 */
  tasks?: Task[]
  /** REQ-613-b6cc/M421-b6cc 容器视觉语言（121 号 R1①，workspace/engineering 模式置位）：
   *  ▦ 容器图标（REQ-618-36a1 起 Appstore）+ 图标数字紧凑徽标；空壳节点不渲染 chevron */
  container?: boolean
  /** REQ-636-0ed0 任务计数（engineering 徽标「N 进行中 · M 等你」；仅列表行携带） */
  taskActiveCount?: number
  taskWaitingCount?: number
  projectCount?: number
  convCount?: number
  /** REQ-614-9fb4/M422-9fb4 归属 chip（121 号 §4.1 互链，仅 project 模式置位）：
   *  已归属项目行「▦ 工程《X》」chip，点击跳工程模块并选中该工程（REQ-638-cf06 称谓随更名） */
  engineeringId?: string
}

const TASK_STATUS_DOT: Record<string, { color: string; label: string }> = {
  todo: { color: 'var(--oa-fg-3)', label: '待开始' },
  in_progress: { color: 'var(--oa-accent)', label: '进行中' },
  waiting: { color: 'var(--oa-warn)', label: '等你' },
  done: { color: 'var(--oa-ok)', label: '已完成' },
  cancelled: { color: 'var(--oa-fg-3)', label: '已取消' },
}

/**
 * 左栏树（原型 06 §3.1 / §3.2）：
 * - mode=agent：智能体节点（头像点 + 会话数轻量数字 + 常驻「＋新对话」「⚙配置」），其下挂该智能体的对话；
 *   双入口共存口径（REQ-549）：直挂对话同现于所属智能体节点——REQ-616-aa64/M424-aa64 C2（121 号 R3）
 *   升级为可点击 chip「▦ 工程《名》」（onOpenEngineering 跳工程模块；存量直挂经迁移 096 回落后仅任务会话带归属，
 *   而任务会话已从智能体页列表剔除（D11）——chip 保留为过渡，标注清理随 REQ-641）；
 * - mode=project：项目节点同样结构，其下挂项目对话；树顶 ⭐ 最近打开虚拟分组（A7，lib/recent.ts；
 *   REQ-622-9268/M432-9268：分组仅项目模块保留）；归属 chip 称谓随更名「▦ 工程《X》」（REQ-638-cf06）；
 * - mode=engineering（REQ-638-cf06/M446-cf06，前身 mode=workspace 工作区树——124 号 §6 左树改任务）：
 *   工程节点（▦ 容器图标）下挂**未完结的顶层任务**（todo/in_progress/waiting；看板只放顶层任务口径同源），
 *   徽标「N 进行中 · M 等你」（task_active_count/task_waiting_count，testid=eng-badge-*）；
 *   行操作「＋ 新建任务」；搜索按任务标题/目标过滤（REQ-587 语义改为任务）；空壳工程不渲染 chevron；
 * - 自绘节点头部 + 子树缩进导轨（替代 antd Collapse），统一行高与间距；会话行仍用 X Conversations（含重命名/删除菜单）；
 * - 整栏可收起为 48px 图标 rail（界面瘦身：沿 Settings/Reference 同款收起基建，记忆 key eino.sidebar.collapsed——
 *   三变体共用、纯视觉收起，不改各模式树语义）。
 */
export default function Sidebar({
  mode,
  agents,
  projects,
  engineerings = [],
  tasks = [],
  conversations,
  activeAgentId,
  activeProjectId,
  activeEngineeringId = null,
  activeTaskId = null,
  onSelectAgent,
  onSelectProject,
  onSelectEngineering,
  onSelectTask,
  onNewAgent,
  onNewProject,
  onNewEngineering,
  onNewConversation,
  onNewTask,
  onConfigureAgent,
  onConfigureProject,
  onConfigureEngineering,
  onOpenEngineering,
  loadErr,
  onRetry,
}: {
  mode: 'agent' | 'project' | 'engineering'
  agents: Agent[]
  projects: Project[]
  /** mode=engineering：工程节点清单（REQ-638-cf06）；mode=project：归属 chip 名称解析清单 */
  engineerings?: Engineering[]
  /** mode=engineering：全部顶层任务（EngineeringPage 一次拉取传入——树按工程分组，免逐节点请求）；
   *  mode=project/agent：任务标题解析表（task_id→title，REQ-640 项目页「任务《标题》的执行」徽标；
   *  REQ-663-e3c5/M473-e3c5 智能体页同款徽标——智能体任务会话回到智能体名下） */
  tasks?: Task[]
  conversations: Conversation[]
  activeAgentId: string | null
  activeProjectId: string | null
  activeEngineeringId?: string | null
  activeTaskId?: string | null
  onSelectAgent: (id: string) => void
  onSelectProject: (id: string) => void
  onSelectEngineering?: (id: string) => void
  onSelectTask?: (id: string) => void
  onNewAgent: () => void
  onNewProject: () => void
  onNewEngineering?: () => void
  onNewConversation: (nodeId: string) => void
  /** REQ-638-cf06：工程模式行操作「＋ 新建任务」（→ 看板快捷建聚焦） */
  onNewTask?: (engId: string) => void
  onConfigureAgent: (id: string) => void
  onConfigureProject: (id: string) => void
  onConfigureEngineering?: (id: string) => void
  /** REQ-614-9fb4 R1②：项目/智能体行归属 chip 点击 → 工程模块选中该工程（121 号 §4.1 互链） */
  onOpenEngineering?: (engId: string) => void
  // REQ-515/M322 三态收口：主列表加载失败由页面透传——错误态不再被空态引导冒充
  loadErr?: string | null
  onRetry?: () => void
}) {
  const { currentConvId, setCurrentConv, bumpData, showToast, setPage } = useUI()
  // 界面瘦身：整栏可收起为 48px 图标 rail（沿 REQ-240① Settings/Reference 同款基建），
  // localStorage 记忆（用户偏好跨 agent/project/engineering 三变体共用——纯视觉收起，不改各模式树语义）
  const rail = useSidebarCollapse('eino.sidebar.collapsed')
  const [open, setOpen] = useState<Record<string, boolean>>({})
  const [renaming, setRenaming] = useState<Conversation | null>(null)
  // REQ-409/M205：跨会话搜索——标题子串过滤（前端内存过滤）
  // REQ-528/M335：内容级第二档——kw≥3 rune 时 FTS 检索消息正文（防抖 400ms），
  // 命中下拉（会话名+消息摘要），点击跳转对应会话；
  // REQ-616-aa64/M424-aa64 D1（121 号 R3）：hit 补 scope/engineering_id/project_id 判据——
  // 命中会话不在当前模块载荷时按 scope 分流跨模块打开（评审 gap-2「点了没反应」修复）
  const [kw, setKw] = useState('')
  const kwTrim = kw.trim().toLowerCase()
  const [contentHits, setContentHits] = useState<{ conversation_id: string; message_id: string; role: string; content: string; scope?: string; engineering_id?: string | null; project_id?: string | null }[] | null>(null)
  useEffect(() => {
    const kwRaw = kw.trim()
    if (kwRaw.length < 3) {
      setContentHits(null)
      return
    }
    const t = setTimeout(() => {
      api.searchMessages(kwRaw).then((r) => setContentHits(r.hits)).catch(() => setContentHits(null))
    }, 400)
    return () => clearTimeout(t)
  }, [kw])
  const convNameById = useMemo(() => {
    const m: Record<string, string> = {}
    for (const c of conversations) m[c.id] = c.title
    return m
  }, [conversations])
  // REQ-640/663：项目页与智能体页任务徽标标题解析（tasks 清单按 task_id 查标题；未命中回落 id）
  const taskTitleOf = (taskID: string) => tasks?.find((t) => t.id === taskID)?.title ?? taskID

  // ---- REQ-616-aa64/M424-aa64 A7（121 号 R3）：⭐ 最近打开虚拟分组（项目模块树顶）----
  // 共用同一 lib/recent.ts（各自独立键）；REQ-622-9268/M432-9268：工程（原工作区）模块树退役本分组。
  const [recentTick, setRecentTick] = useState(0)
  useEffect(() => {
    const h = () => setRecentTick((t) => t + 1)
    window.addEventListener(RECENT_EVENT, h)
    return () => window.removeEventListener(RECENT_EVENT, h)
  }, [])
  const recentKind: RecentKind | null = mode === 'project' ? 'project' : null
  const recentItems = useMemo<Array<{ id: string; name: string; engineeringId?: string }>>(() => {
    if (!recentKind) return []
    const ids = getRecent(recentKind)
    return ids.map((id) => projects.find((x) => x.id === id)).filter((x): x is Project => !!x)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [recentKind, projects, recentTick])

  // 搜索 placeholder 动态化（工程模式=任务搜索，REQ-587 语义改为任务标题/目标）
  const searchPlaceholder =
    mode === 'agent'
      ? '搜索会话/智能体/消息内容'
      : mode === 'engineering'
        ? '搜索本工程任务（标题/目标）'
        : '搜索全部项目与会话/消息内容'

  // 命中条目来源标注（防同名误解——同一会话名在不同项目/工程下重名时定位归属）
  const hitSourceLabel = (h: { scope?: string; engineering_id?: string | null; project_id?: string | null; conversation_id: string }) => {
    const conv = conversations.find((c) => c.id === h.conversation_id)
    const scope = conv?.scope ?? h.scope
    const engId = conv?.engineering_id ?? h.engineering_id ?? undefined
    const pId = conv?.project_id ?? h.project_id ?? undefined
    if (scope === 'project') {
      const p = projects.find((x) => x.id === pId)
      return p ? `项目《${p.name}》` : '项目会话'
    }
    if (engId) {
      const w = engineerings.find((x) => x.id === engId)
      return w ? `工程《${w.name}》任务会话` : '工程任务会话'
    }
    return '智能体页'
  }

  // 命中点击——当前载荷内且归属本模块语义 → 直接打开；否则按 scope 分流跨模块
  const openHit = (h: { conversation_id: string; scope?: string; engineering_id?: string | null; project_id?: string | null }) => {
    setContentHits(null)
    setKw('')
    const conv = conversations.find((c) => c.id === h.conversation_id)
    const inModule =
      conv &&
      ((mode === 'agent' && conv.scope === 'agent') ||
        (mode === 'project' && conv.scope === 'project'))
    if (conv && inModule) {
      openConversation(conv.id)
      return
    }
    if (h.scope === 'agent' || h.scope === 'project') {
      gotoConversation({ id: h.conversation_id, scope: h.scope, engineering_id: h.engineering_id ?? undefined, project_id: h.project_id ?? undefined })
    } else {
      showToast('该会话不在当前视图范围，请到对应模块查找', 'err')
    }
  }

  const nodes = useMemo<TreeNode[]>(() => {
    const byCreated = (a: Conversation, b: Conversation) => b.updated_at.localeCompare(a.updated_at) // REQ-409：最近优先
    const match = (c: Conversation) => !kwTrim || c.title.toLowerCase().includes(kwTrim)
    const matchTask = (t: Task) => !kwTrim || t.title.toLowerCase().includes(kwTrim) || t.description.toLowerCase().includes(kwTrim)
    if (mode === 'agent') {
      // REQ-186：内置助手节点置顶（内置徽标、无配置入口）；用户智能体照常
      return agents
        .slice()
        .sort((x, y) => (y.is_builtin ? 1 : 0) - (x.is_builtin ? 1 : 0))
        .map((a) => ({
          key: a.id,
          name: a.name,
          logo: a.logo_url,
          backend: a.inference_backend,
          builtin: !!a.is_builtin,
          convs: conversations.filter((c) => c.scope === 'agent' && c.agent_id === a.id && match(c)).sort(byCreated),
        }))
        .filter((n) => !kwTrim || n.convs.length > 0 || n.name.toLowerCase().includes(kwTrim))
    }
    if (mode === 'engineering') {
      // REQ-638-cf06/M446-cf06：工程树——节点下挂**未完结顶层任务**（todo/in_progress/waiting；
      // 已完成进看板「已完成」列不占树，已取消不占）；徽标=任务计数尾列（后端出数，非前端聚合）；
      // 搜索按任务标题/目标过滤（REQ-587 语义）
      return engineerings
        .map((eng) => ({
          key: eng.id,
          name: eng.name,
          container: true,
          taskActiveCount: eng.task_active_count ?? 0,
          taskWaitingCount: eng.task_waiting_count ?? 0,
          convs: [] as Conversation[],
          tasks: tasks.filter((t) => t.engineering_id === eng.id && t.status !== 'done' && t.status !== 'cancelled' && matchTask(t)),
        }))
        .filter((n) => !kwTrim || (n.tasks?.length ?? 0) > 0 || n.name.toLowerCase().includes(kwTrim))
    }
    return projects
      .map((p) => ({
        key: p.id,
        name: p.name,
        // REQ-614-9fb4 R1②：归属 chip 数据（engineering_id 非空即已归属；名称由 engineerings 清单解析）
        engineeringId: p.engineering_id || undefined,
        convs: conversations.filter((c) => c.scope === 'project' && c.project_id === p.id && match(c)).sort(byCreated),
      }))
      .filter((n) => !kwTrim || n.convs.length > 0 || n.name.toLowerCase().includes(kwTrim))
  }, [mode, agents, projects, engineerings, tasks, conversations, kwTrim])

  const activeId = mode === 'agent' ? activeAgentId : mode === 'engineering' ? activeEngineeringId : activeProjectId

  // 选中节点自动展开
  useEffect(() => {
    if (activeId) setOpen((o) => (o[activeId] ? o : { ...o, [activeId]: true }))
  }, [activeId])

  const selectNode = (id: string) => {
    if (mode === 'agent') onSelectAgent(id)
    else if (mode === 'engineering') {
      pushRecent('engineering', id) // A7：工程树选中入最近记录
      onSelectEngineering?.(id)
    } else {
      pushRecent('project', id) // A7：项目树选中入最近记录
      onSelectProject(id)
    }
  }

  // REQ-211：跨智能体直接点选会话——点击会话若归属智能体与当前选中不同，与 setCurrentConv
  // 同批原子切换选中智能体（React 18 自动批处理）；项目/工程模式无跨实体切换语义，直接激活会话。
  const openConversation = (convId: string) => {
    if (mode === 'agent') {
      const conv = conversations.find((c) => c.id === convId)
      if (conv?.agent_id && conv.agent_id !== activeAgentId) onSelectAgent(conv.agent_id)
    }
    setCurrentConv(convId)
  }

  // 点击节点头部：展开/收起；展开时同时选中该节点
  const toggleNode = (id: string) => {
    const next = !open[id]
    setOpen((o) => ({ ...o, [id]: next }))
    if (next) selectNode(id)
  }

  const isAgent = mode === 'agent'
  const isEng = mode === 'engineering'
  const configure = (id: string) => {
    if (isAgent) onConfigureAgent(id)
    else if (isEng) onConfigureEngineering?.(id)
    else onConfigureProject(id)
  }

  const removeConversation = (id: string) => {
    confirmAction('删除该对话及其全部消息？', '删除后不可恢复。', async () => {
      try {
        await api.deleteConversation(id)
        if (currentConvId === id) setCurrentConv(null)
        bumpData()
      } catch (e: any) {
        showToast(e.message, 'err')
      }
    })
  }

  const renameConversation = async (name: string) => {
    const target = renaming
    setRenaming(null)
    if (!target) return
    try {
      await api.updateConversation(target.id, { ...target, title: name })
      bumpData()
    } catch (e: any) {
      showToast(e.message, 'err')
    }
  }

  // 收起态：48px 图标 rail（仅展开钮）——面板收窄由既有 .sidebar-panel:has 兜底规则承接
  if (rail.collapsed) {
    return <CollapsedRail onExpand={rail.toggle} ariaLabel="会话侧栏（已收起）" />
  }

  return (
    <div className="sidebar">
      <div className="side-head">
        <span className="side-title">{isAgent ? '智能体' : isEng ? '工程' : '项目'}</span>
        <span className="side-count">{nodes.length}</span>
        {/* REQ-326 迭代四：新建入口 + 化并入标题行右端（原整幅虚线钮退役；空态引导保留显式 CTA） */}
        <Button
          type="text"
          size="small"
          className="side-head-add"
          icon={<PlusOutlined />}
          title={`新建${isAgent ? '智能体' : isEng ? '工程' : '项目'}`}
          aria-label={`新建${isAgent ? '智能体' : isEng ? '工程' : '项目'}`}
          onClick={isAgent ? onNewAgent : isEng ? (onNewEngineering ?? (() => {})) : onNewProject}
        />
        {/* 界面瘦身：整栏收起为 48px 图标 rail（同 Settings/Reference 侧栏基建，状态记忆 eino.sidebar.collapsed） */}
        <SidebarCollapseButton onClick={rail.toggle} />
      </div>

      {/* REQ-409/M205：会话搜索（标题子串过滤+节点收敛）；工程模式=任务搜索（REQ-587 语义）。
          REQ-616-aa64/M424-aa64 D1（121 号 R3）：placeholder 动态化范围提示＋命中条目来源标注＋
          命中不在当前载荷按 scope 分流跨模块打开＋空结果补跳智能体页引导 */}
      <div style={{ padding: '0 10px 6px' }}>
        <Input
          size="small"
          allowClear
          placeholder={searchPlaceholder}
          prefix={<SearchOutlined style={{ color: 'var(--oa-fg-3)' }} />}
          value={kw}
          onChange={(e) => setKw(e.target.value)}
          data-testid="conv-search"
        />
          {/* D1 空结果引导仅双模块（agent 模式本身全量载荷，无「范围外」语义） */}
          {kwTrim && mode !== 'agent' && nodes.length === 0 && !(contentHits && contentHits.length > 0) && (
            <div className="side-node-empty" style={{ margin: '6px 2px 0' }} data-testid="search-empty-guide">
              本模块无命中——
              <a
                onClick={() => setPage('agents')}
                style={{ cursor: 'pointer' }}
                data-testid="search-empty-guide-agents"
              >到智能体页搜索全部会话</a>
            </div>
          )}
        {contentHits && contentHits.length > 0 && (
          <div data-testid="content-hits" style={{ margin: '6px 0 0', maxHeight: 200, overflowY: 'auto', display: 'flex', flexDirection: 'column', gap: 4 }}>
            {contentHits.slice(0, 8).map((h) => (
              <div
                key={h.message_id}
                style={{ padding: '4px 8px', borderRadius: 6, cursor: 'pointer', background: 'var(--oa-bg-subtle)', fontSize: 'var(--oa-fs-caption)' }}
                onClick={() => openHit(h)}
              >
                <span style={{ color: 'var(--oa-fg-3)', marginRight: 6 }}>
                  {h.role === 'assistant' ? '结论' : '提问'} · {convNameById[h.conversation_id] ?? '会话'}
                  <span title={`来源：${hitSourceLabel(h)}`} style={{ marginLeft: 4 }}>〔{hitSourceLabel(h)}〕</span>
                </span>
                <span style={{ color: 'var(--oa-fg-2)' }}>{h.content.slice(0, 60)}{h.content.length > 60 ? '…' : ''}</span>
              </div>
            ))}
          </div>
        )}
      </div>

      <div className="conv-list">
        {loadErr ? (
          <LoadErrorAlert
            title={isAgent ? '智能体列表加载失败' : isEng ? '工程列表加载失败' : '项目列表加载失败'}
            message={loadErr}
            onRetry={onRetry}
            style={{ margin: 12 }}
          />
        ) : (
          nodes.length === 0 && (
            isAgent ? (
            <EmptyGuide
              title="创建第一个智能体"
              steps={[
                '起个名称，一句话描述职责',
                '模型连接可留空',
                '要执行动作就勾选工具',
              ]}
              actionLabel="＋ 新建智能体"
              onAction={onNewAgent}
              footer="创建后点节点上的 ＋ 新建对话。"
            />
          ) : isEng ? (
            // REQ-638-cf06/M446-cf06：工程空态引导（任务板动线：一句话建任务→等你→确认完成）
            // footer 沿正式关系句单源（新句随 REQ-641 语义收口）
            <EmptyGuide
              title="创建第一个工程"
              steps={[
                '起个名称，一句话描述场景',
                '可选设默认知识库/方案/智能体',
                '一句话建任务交给它',
              ]}
              actionLabel="＋ 新建工程"
              onAction={onNewEngineering ?? (() => {})}
              footer={RELATION_SENTENCE}
            />
          ) : (
            // REQ-616-aa64/M424-aa64 D2（121 号 R3）：空态互链提示——提及对方模块
            <EmptyGuide
              title="创建第一个项目"
              steps={[
                '起个名称，选择协作模式',
                '可绑本地目录，产物与 Git 可见',
                '配置成员与主智能体',
              ]}
              actionLabel="＋ 新建项目"
              onAction={onNewProject}
              footer={RELATION_SENTENCE}
            />
          )
          )
        )}

        {/* REQ-616-aa64/M424-aa64 A7（121 号 R3）：⭐ 最近打开虚拟分组（项目模块树顶；
            重度项目用户 ≤2 跳补偿——120 号评审 misalignment 件；智能体/工程页不设） */}
        {recentItems.length > 0 && (
          <div className="side-recent" data-testid={`recent-group-${recentKind}`}>
            <div className="side-recent-title">⭐ 最近打开</div>
            {recentItems.map((r) => {
              const engId = (r as { engineeringId?: string }).engineeringId
              const engName = engId ? engineerings.find((w) => w.id === engId)?.name : undefined
              return (
                <button
                  key={r.id}
                  type="button"
                  className="side-recent-row"
                  data-testid={`recent-row-${r.id}`}
                  title={`打开项目「${r.name}」`}
                  onClick={() => selectNode(r.id)}
                >
                  <span className="side-recent-name">{r.name || '未命名项目'}</span>
                  {engName && <span className="proj-ws-chip" title={`已归属工程「${engName}」`}>▦ {engName}</span>}
                </button>
              )
            })}
          </div>
        )}

        {nodes.map((n) => {
          // chevron 诚实化：空壳节点（工程无未完结任务且计数为 0）不渲染箭头——可展开性如实
          const hasSub = mode !== 'engineering' || (n.tasks?.length ?? 0) > 0 || (n.taskActiveCount ?? 0) + (n.taskWaitingCount ?? 0) > 0
          const expanded = hasSub && !!open[n.key]
          const active = activeId === n.key
          return (
            <div key={n.key} className={`side-node${active ? ' active' : ''}`}>
              <div className="side-node-row">
                <button
                  type="button"
                  className="side-node-head"
                  aria-expanded={hasSub ? expanded : undefined}
                  onClick={() => (hasSub ? toggleNode(n.key) : selectNode(n.key))}
                >
                  {hasSub ? (
                    <span className="side-node-chev">{expanded ? <DownOutlined /> : <RightOutlined />}</span>
                  ) : null}
                  {(n.container || isEng) && (
                    <span className="side-node-ico" aria-hidden="true"><AppstoreOutlined /></span>
                  )}
                  <span className="side-node-name" title={n.name}>{n.name || (mode === 'engineering' ? '未命名工程' : mode === 'project' ? '未命名项目' : '未命名智能体')}</span>
                  {isEng ? (
                    // REQ-638-cf06/M446-cf06：徽标「N 进行中 · M 等你」（任务计数尾列；testid 随更名 eng-badge-*）
                    <span className="side-node-badge" data-testid={`eng-badge-${n.key}`} title={`进行中 ${n.taskActiveCount ?? 0} · 等你 ${n.taskWaitingCount ?? 0}`}>
                      <span className="side-badge-item" style={{ color: (n.taskActiveCount ?? 0) > 0 ? 'var(--oa-accent)' : undefined }}>{n.taskActiveCount ?? 0} 行</span>
                      <span className="side-badge-item" style={{ color: (n.taskWaitingCount ?? 0) > 0 ? 'var(--oa-warn)' : undefined }}>{n.taskWaitingCount ?? 0} 等</span>
                    </span>
                  ) : (
                    n.container && (
                      <span className="side-node-badge" data-testid={`ws-badge-${n.key}`} title={`名下项目 ${n.projectCount ?? 0} · 对话 ${n.convCount ?? 0}`}>
                        {/* REQ-618-36a1/M426-36a1 徽标紧凑化：图标数字芯片（完整口径在 title） */}
                        <span className="side-badge-item"><MessageOutlined /> {n.convCount ?? 0}</span>
                      </span>
                    )
                  )}
                  {/* REQ-488：彩色 Tag 灰字化——内置标注为中性灰字（非状态色） */}
                  {n.builtin && <span style={{ margin: 0, fontSize: 'var(--oa-fs-caption)', lineHeight: '16px', color: 'var(--oa-fg-3)' }}>内置</span>}
                </button>
                {/* REQ-614-9fb4 R1②：已归属项目行「▦ 工程《X》」chip（称谓随更名，REQ-638-cf06；
                    独立按钮 stopPropagation 不触发行选中/展开） */}
                {mode === 'project' && (() => {
                  const engId = n.engineeringId
                  if (!engId) return null
                  const engName = engineerings.find((w) => w.id === engId)?.name ?? engId
                  return (
                    <button
                      type="button"
                      className="proj-ws-chip"
                      data-testid={`proj-ws-chip-${n.key}`}
                      title={`默认上下文来源工程「${engName}」——点击到工程模块查看`}
                      onClick={(e) => { e.stopPropagation(); onOpenEngineering?.(engId) }}
                    >
                      ▦ 工程《{engName}》
                    </button>
                  )
                })()}
                {/* REQ-326 迭代四：行内操作悬停显现＋齿轮改三点；工程模式行操作=「＋ 新建任务」 */}
                <span className="side-node-ops">
                  {isEng ? (
                    <Button type="text" size="small" icon={<PlusOutlined />} title="新建任务" aria-label={`在 ${n.name} 新建任务`} onClick={() => onNewTask?.(n.key)} />
                  ) : (
                    <Button type="text" size="small" icon={<PlusOutlined />} title={n.builtin ? '与平台助手开始对话' : '新建对话'} onClick={() => onNewConversation(n.key)} />
                  )}
                  <Button type="text" size="small" icon={<EllipsisOutlined />} title={n.builtin ? '配置平台助手' : '配置'} onClick={() => configure(n.key)} />
                </span>
              </div>

              {expanded && isEng && (
                // REQ-638-cf06：工程节点子树=未完结顶层任务（点行打开任务详情；行操作仅选中）
                <div className="side-node-children">
                  {(n.tasks?.length ?? 0) === 0 ? (
                    <div className="side-node-empty">
                      {(n.taskActiveCount ?? 0) + (n.taskWaitingCount ?? 0) > 0
                        ? `本工程共 ${(n.taskActiveCount ?? 0) + (n.taskWaitingCount ?? 0)} 个未完结任务——点名称选中载入`
                        : '暂无进行中的任务 · 点 ＋ 新建任务'}
                    </div>
                  ) : (
                    n.tasks!.map((t) => {
                      const dot = TASK_STATUS_DOT[t.status] ?? TASK_STATUS_DOT.todo
                      const taskActive = activeTaskId === t.id
                      return (
                        <button
                          key={t.id}
                          type="button"
                          className={`side-task-row${taskActive ? ' active' : ''}`}
                          data-testid={`side-task-${t.id}`}
                          title={t.title}
                          onClick={() => onSelectTask?.(t.id)}
                          style={{
                            display: 'flex', alignItems: 'center', gap: 6, width: '100%', border: 'none',
                            background: taskActive ? 'var(--oa-bg-subtle)' : 'transparent', cursor: 'pointer',
                            padding: '4px 8px 4px 22px', fontSize: 'var(--oa-fs-caption)', textAlign: 'left', borderRadius: 6, color: 'inherit',
                          }}
                        >
                          <span style={{ width: 7, height: 7, borderRadius: 4, flex: 'none', background: dot.color }} aria-hidden="true" />
                          <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', flex: 1 }}>{t.title}</span>
                          {t.status === 'waiting' && <span style={{ fontSize: 'var(--oa-fs-caption)', color: 'var(--oa-warn)', flex: 'none' }}>等你</span>}
                        </button>
                      )
                    })
                  )}
                </div>
              )}

              {expanded && !isEng && (
                <div className="side-node-children">
                  {n.convs.length === 0 ? (
                    <div className="side-node-empty">暂无对话 · 点 ＋ 新建</div>
                  ) : (
                    <Conversations
                      items={n.convs.map((c) => ({
                        key: c.id,
                        // REQ-549 双入口共存标注 → REQ-616-aa64/M424-aa64 C2（121 号 R3）：智能体页
                        // 直挂对话 chip「▦ 工程《名》」——点击经 onOpenEngineering 跳工程模块选中该工程
                        // （存量直挂经迁移 096 回落后此形态仅任务会话——REQ-663 起任务会话走任务徽标，
                        // 工程 chip 只剩非任务的直挂残留）
                        label:
                          c.task_id ? (
                            // REQ-640-e9c6/M448-e9c6 §4.6：项目页任务绑定会话「任务」徽标（点击跳工程页任务详情；
                            // stopPropagation 不触发行选中）。
                            // REQ-663-e3c5/M473-e3c5：智能体页同款——智能体任务会话回到执行主体（智能体）名下
                            // （124 号 D11 智能体侧反转），任务徽标是它在智能体页的身份标识。
                            // 徽标取短标签「▸ 任务」且置于标题之前：左栏仅 188px，长标题会把不收缩的徽标挤出
                            // 可视区（走查实测）；完整任务名进 title，会话标题本就等于任务标题不重复
                            <span style={{ display: 'inline-flex', alignItems: 'center', gap: 4, minWidth: 0 }}>
                              <button
                                type="button"
                                className="proj-ws-chip"
                                data-testid={mode === 'project' ? `proj-task-chip-${c.id}` : `agent-task-chip-${c.id}`}
                                title={`任务《${taskTitleOf(c.task_id)}》的执行——点击到工程页打开任务`}
                                onClick={(e) => { e.stopPropagation(); gotoTask(c.task_id!) }}
                              >
                                ▸ 任务
                              </button>
                              <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{c.title || '未命名对话'}</span>
                            </span>
                          ) : mode === 'agent' && c.engineering_id ? (
                            <span style={{ display: 'inline-flex', alignItems: 'center', gap: 4, minWidth: 0 }}>
                              <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{c.title || '未命名对话'}</span>
                              <button
                                type="button"
                                className="proj-ws-chip"
                                data-testid={`agent-ws-chip-${c.id}`}
                                title={`归属工程「${engineerings.find((w) => w.id === c.engineering_id)?.name ?? c.engineering_id}」——点击到工程模块查看`}
                                onClick={(e) => { e.stopPropagation(); onOpenEngineering?.(c.engineering_id!) }}
                              >
                                ▦ 工程《{engineerings.find((w) => w.id === c.engineering_id)?.name ?? c.engineering_id}》
                              </button>
                            </span>
                          ) : (
                            (c.title || '未命名对话')
                          ),
                      }))}
                      activeKey={currentConvId ?? undefined}
                      onActiveChange={openConversation}
                      menu={(c) => ({
                        items: [
                          { key: 'rename', label: '重命名', icon: <EditOutlined /> },
                          { key: 'delete', label: '删除', icon: <DeleteOutlined />, danger: true },
                        ],
                        onClick: ({ key }) => {
                          const conv = n.convs.find((x) => x.id === c.key)
                          if (!conv) return
                          if (key === 'rename') setRenaming(conv)
                          else if (key === 'delete') removeConversation(conv.id)
                        },
                      })}
                    />
                  )}
                </div>
              )}
            </div>
          )
        })}

        {nodes.length > 0 && <div className="empty-hint">{isEng ? '点 ＋ 新建任务' : '点 ＋ 新建对话'}</div>}
      </div>

      {renaming && (
        <NameModal
          open
          title="重命名对话"
          placeholder="对话名称"
          okText="保存"
          onCancel={() => setRenaming(null)}
          onSubmit={renameConversation}
        />
      )}
    </div>
  )
}
