import { useEffect, useMemo, useRef, useState } from 'react'
import { Splitter, Typography } from 'antd'
import { api } from '../api/client'
import type { Agent, Conversation, Engineering, Task } from '../api/types'
import { useUI } from '../store/ui'
import { SIDEBAR_WIDTH, sidebarDefaultSize, sidebarRemember } from '../lib/layout'
import Sidebar from '../components/Sidebar'
import OnboardingGuide from '../components/OnboardingGuide'
import ChatWindow from '../components/ChatWindow'
import AgentModal from '../components/AgentModal'
import AgentSidePanel from '../components/AgentSidePanel'

/**
 * 智能体视图（原型 06 §3.1）：
 * 左栏为智能体折叠列表（每节点常驻「＋新对话」「⚙配置」），右侧为对话窗口。
 * REQ-103：智能体配置改为右侧边栏配置视图（原 AgentModal 编辑表单迁入）；AgentModal 仅用于新建。
 */
export default function AgentsPage() {
  const { currentConvId, setCurrentConv, dataVersion, bumpData, showToast } = useUI()
  const [agents, setAgents] = useState<Agent[]>([])
  const [loadErr, setLoadErr] = useState<string | null>(null) // REQ-515/M322 三态收口
  const [convs, setConvs] = useState<Conversation[]>([])
  // REQ-536/M390 现场恢复：选中智能体进 sessionStorage（eino.agent.active）
  // REQ-577/M392：工程清单（直挂对话头部徽标名解析）
  const [workspaces, setEngineerings] = useState<Engineering[]>([])
  // REQ-663-e3c5/M473-e3c5：任务清单（会话行任务徽标的标题解析——智能体任务会话回到智能体名下）
  const [tasks, setTasks] = useState<Task[]>([])
  const [activeAgentId, setActiveAgentId] = useState<string | null>(() => {
    try {
      return sessionStorage.getItem('eino.agent.active')
    } catch {
      return null
    }
  })
  useEffect(() => {
    try {
      if (activeAgentId) sessionStorage.setItem('eino.agent.active', activeAgentId)
      else sessionStorage.removeItem('eino.agent.active')
    } catch {}
  }, [activeAgentId])
  // REQ-577/M392：工程清单拉取（直挂对话头部徽标名解析；失败静默=徽标回落显示 id）
  useEffect(() => {
    api.listEngineerings().then((r) => setEngineerings(r ?? [])).catch(() => {})
  }, [])
  // REQ-584/M399：删除工程「查看回落对话」直达（eino.focus.conv——convs 载入后选中该会话+归属智能体）。
  // REQ-614-9fb4 R1②：补 scope 防线——本页只消费直挂（scope=agent）键；项目会话键留给项目模块
  // （121 号 §5.2 focus.conv 按 scope 分流后，到达侧协议各模块一致，防本页载荷误吃项目会话键）。
  // 两段式（同 ProjectsPage/EngineeringPage R1②）：先提交智能体选中，归属匹配后的下一个 effect
  // 再 setCurrentConv——防 zustand 同步更新与 useState 批处理的提交错位被归位守卫清空。
  const pendingConvRef = useRef<string | null>(null)
  useEffect(() => {
    if (convs.length === 0) return
    const convId = sessionStorage.getItem('eino.focus.conv')
    if (!convId) return
    const conv = convs.find((c) => c.id === convId)
    if (conv && conv.scope === 'agent') {
      sessionStorage.removeItem('eino.focus.conv')
      if (conv.agent_id) setActiveAgentId(conv.agent_id)
      pendingConvRef.current = conv.id
    }
  }, [convs])
  useEffect(() => {
    const pend = pendingConvRef.current
    if (!pend) return
    const conv = convs.find((c) => c.id === pend)
    if (conv && conv.agent_id === activeAgentId) {
      pendingConvRef.current = null
      setCurrentConv(conv.id)
    }
  }, [activeAgentId, convs, setCurrentConv])
  useEffect(() => {
    const gotoAgents = () => {
      try {
        sessionStorage.setItem('eino.focus.conv', sessionStorage.getItem('eino.focus.conv.pending') ?? '')
        sessionStorage.removeItem('eino.focus.conv.pending')
      } catch { /* 静默 */ }
    }
    window.addEventListener('eino:goto.agents', gotoAgents)
    return () => window.removeEventListener('eino:goto.agents', gotoAgents)
  }, [])
  // REQ-461/M261：被引用面板深链（eino.agents.focus）——agents 载入后自动选中
  useEffect(() => {
    if (agents.length === 0) return
    const focus = localStorage.getItem('eino.agents.focus')
    if (focus && agents.some((a) => a.id === focus)) {
      localStorage.removeItem('eino.agents.focus')
      setActiveAgentId(focus)
      setSidePanelOpen(true)
    }
  }, [agents])
  const [createOpen, setCreateOpen] = useState(false)
  // REQ-103：右侧智能体侧边栏（配置视图）开合
  const [sidePanelOpen, setSidePanelOpen] = useState(false)
  // REQ-360/M161：跨模块预填启动消息（构建平面「在智能体对话中构建/转到对话继续」跳转载荷）——
  // 挂载时一次性消费 eino.chat.preset：新建该智能体会话并预填（预填不代发，最后一脚留给用户）。
  // 以会话 id 匹配下发，防后续手动新建会话吃到陈旧载荷。
  const draftRef = useRef<{ convId: string; msg: string } | null>(null)

  useEffect(() => {
    const raw = localStorage.getItem('eino.chat.preset')
    if (!raw) return
    localStorage.removeItem('eino.chat.preset')
    let agentId = ''
    let msg = ''
    try {
      const p = JSON.parse(raw)
      agentId = p?.agentId ?? ''
      msg = p?.msg ?? ''
    } catch {
      return
    }
    if (!agentId || !msg) return
    ;(async () => {
      try {
        const c = await api.createConversation({ scope: 'agent', agent_id: agentId, title: '新对话' })
        bumpData()
        setActiveAgentId(agentId)
        setCurrentConv(c.id)
        draftRef.current = { convId: c.id, msg }
      } catch {
        /* 建会话失败静默（跳转方已有 toast 语境） */
      }
    })()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  const reload = () => {
    // REQ-515/M322 三态收口：主列表失败进错误态（LoadErrorAlert），不再吞成空列表
    api.listAgents().then((as) => {
      setAgents(as)
      setLoadErr(null)
      setActiveAgentId((cur) => (cur && as.some((a) => a.id === cur) ? cur : (as[0]?.id ?? null)))
    }).catch((e) => {
      setAgents([])
      setLoadErr(e?.message ?? '智能体列表加载失败')
    })
    api.listConversations().then((cs) => {
      setConvs(cs)
      const selected = cs.find((c) => c.id === useUI.getState().currentConvId)
      if (selected?.scope === 'agent' && selected.agent_id) setActiveAgentId(selected.agent_id)
    }).catch(() => setConvs([]))
    api.listTasks({ top: false }).then(setTasks).catch(() => setTasks([]))
  }

  useEffect(reload, [dataVersion])

  const activeAgent = agents.find((a) => a.id === activeAgentId) ?? null
  const currentConv = useMemo(() => convs.find((c) => c.id === currentConvId) ?? null, [convs, currentConvId])

  // 选中对话不属于当前智能体（或属于项目）时，归位到空态
  useEffect(() => {
    if (currentConv && !(currentConv.scope === 'agent' && currentConv.agent_id === activeAgentId)) {
      setCurrentConv(null)
    }
  }, [activeAgentId, currentConv])

  // 为指定智能体新建对话
  const newConversation = async (agentId: string) => {
    try {
      const c = await api.createConversation({ scope: 'agent', agent_id: agentId, title: '新对话' })
      bumpData()
      setActiveAgentId(agentId)
      setCurrentConv(c.id)
    } catch (e: any) {
      showToast(e.message, 'err')
    }
  }

  /** 智能体节点 ⚙ → 右侧边栏配置视图（侧边栏若未开则同时打开） */
  const configureAgent = (agentId: string) => {
    // REQ-213：内置助手与普通智能体统一——配置入口同为配置侧板（身份字段只读、
    // 基座工具禁用、提案横幅内置行呈现）；REQ-192 的「跳设置页」路径退役。
    setActiveAgentId(agentId)
    setSidePanelOpen(true)
  }

  /** REQ-616-aa64/M424-aa64 C2（121 号 R3）：智能体页直挂对话「⌂ 工程《名》」chip → 工程模块
   *  选中该工程（跨模块互链；协议同 ProjectsPage 归属 chip——focus.workspace 写键+setPage+
   *  goto.workspace 事件，挂载消费/响应式监听双入口承接） */
  const openEngineeringInEngineeringModule = (wsId: string) => {
    try {
      sessionStorage.setItem('eino.focus.engineering', wsId)
    } catch { /* 配额满静默（沿 REQ-509 口径） */ }
    useUI.getState().setPage('engineerings')
    window.dispatchEvent(new CustomEvent('eino:goto.engineering'))
  }

  /** ChatWindow「配置」→ 打开当前智能体侧边栏配置视图 */

  const onAgentCreated = (id: string) => {
    setCreateOpen(false)
    reload()
    setActiveAgentId(id)
    setSidePanelOpen(true)
    showToast('智能体已创建，请在侧边栏完善配置')
  }

  return (
    <>
    <OnboardingGuide />
    <Splitter
      className="main sidebar-splitter"
      onResizeEnd={sidebarRemember}
    >
      <Splitter.Panel defaultSize={sidebarDefaultSize()} min={SIDEBAR_WIDTH.min} max={SIDEBAR_WIDTH.max} className="sidebar-panel">
        <Sidebar
          mode="agent"
          agents={agents}
          projects={[]}
          engineerings={workspaces}
          tasks={tasks}
          conversations={convs}
          activeAgentId={activeAgentId}
          activeProjectId={null}
          onSelectAgent={setActiveAgentId}
          onSelectProject={() => {}}
          onNewAgent={() => setCreateOpen(true)}
          onNewProject={() => {}}
          onNewConversation={newConversation}
          onConfigureAgent={configureAgent}
          onConfigureProject={() => {}}
          onOpenEngineering={openEngineeringInEngineeringModule}
          loadErr={loadErr}
          onRetry={reload}
        />
      </Splitter.Panel>
      <Splitter.Panel className="content-panel">
        {/* REQ-103：对话区 + 右侧智能体侧边栏（flex 兄弟节点，互不遮挡） */}
        <div className="proj-content-row">
          <div className="proj-content-main">
            {currentConv && currentConv.scope === 'agent' ? (
              <ChatWindow
                conversation={currentConv}
                agents={agents}
                projects={[]}
                engineerings={workspaces}
                onConversationUpdated={reload}
                onToggleSidePanel={() => setSidePanelOpen((o) => !o)}
                initialDraft={draftRef.current?.convId === currentConv.id ? draftRef.current.msg : undefined}
              />
            ) : (
              // REQ-488：空态单列一行灰字（REQ-483 视觉语言——去 Result 盒与开场大钮）
              <div className="page" style={{ padding: '48px 40px' }}>
                <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-body)' }} data-testid="agents-empty-quiet">
                  在左侧选择智能体，与其开始对话；节点上的 ＋ 可新建对话。
                </Typography.Text>
              </div>
            )}
          </div>

          {/* REQ-237：侧板常驻挂载（REQ-217⑤「默认收缩 44px 竖条常驻右侧」定案落地）——
              竖条随选中智能体常驻，open 仅控制展开/收缩，头部收放按钮与竖条入口同源 */}
          {activeAgent && (
            <AgentSidePanel
              agent={activeAgent}
              open={sidePanelOpen}
              onOpenChange={setSidePanelOpen}
              onChanged={reload}
            />
          )}
        </div>

        {createOpen && <AgentModal onClose={() => setCreateOpen(false)} onCreated={onAgentCreated} />}
      </Splitter.Panel>
    </Splitter>
    </>
  )
}
