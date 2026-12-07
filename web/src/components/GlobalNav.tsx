import type { ReactNode } from 'react'
import { Tooltip } from 'antd'
import {
  ApartmentOutlined,
  AppstoreOutlined,
  BookOutlined,
  DatabaseOutlined,
  MenuFoldOutlined,
  MenuUnfoldOutlined,
  MoonOutlined,
  ProjectOutlined,
  RobotOutlined,
  SettingOutlined,
  SunOutlined,
  ThunderboltOutlined,
} from '@ant-design/icons'
import { useEffect, useState } from 'react'
import { readTheme, THEME_EVENT, toggleTheme } from '../lib/theme'
import { api } from '../api/client'
import { useUI, type PageKey } from '../store/ui'

// ---------------------------------------------------------------------------
// REQ-326①：全局导航自顶部横排（TopNav，已退役）迁左侧可收缩侧边栏——
// web/客户端同一 SPA（REQ-321/324 WebView 直载 127.0.0.1:8080），客户端窗口可缩，
// 顶部横排导航不可收缩、窄窗退化最重；左置后全站收敛「左全局导航（可收）+ 模块内容区」。
//   展开态：品牌区（仅图标，词标/副标题已随界面瘦身退役）+ 五模块（图标 + 名称；REQ-326 迭代三：一句话定位小字退役——
//     开发者反馈「模块名下小字描述太杂乱」，模块定位语义由 17 号 IA 档与各模块首屏承载）；
//   收起态：48px 图标列（沿 CollapsedRail 基建形态，Tooltip 右置）；
//   底部工具区：主题切换 + 平台知识（低频阅读入口自主导航组移此）+ 设置（VS Code 齿轮惯例，原顶栏右端入口迁此）；
//   窄窗自适应：<1080px 强制收起（transient 不写记忆，宽窗恢复用户偏好）。
//   REQ-111 五项导航组织语义不变（六入口 + 设置同一批；界面瘦身：平台知识移底部工具区，入口集合不变），仅承载形态演进。
// ---------------------------------------------------------------------------

const PAGES: { key: PageKey; label: string; icon: ReactNode }[] = [
  { key: 'agents', label: '智能体', icon: <RobotOutlined /> },
  // REQ-597 显示层改名已随双模块分立反转（REQ-614-9fb4/M422-9fb4，121 号 R1②）：
  //   「项目」恢复独立导航（label/图标回 REQ-597 前形态——ProjectOutlined；key/route 语义归位），
  //   执行容器（平铺树/项目会话/协作模板/Git 文件）完整体验回归项目模块。
  { key: 'projects', label: '项目', icon: <ProjectOutlined /> },
  // REQ-613-b6cc/M421-b6cc 独立模块导航项（121 号 R1①）；REQ-638-cf06/M446-cf06 更名「工程」
  //   （key=engineerings，路由 /engineerings；▦ 图标语言保留）——任务板＋场景默认值＋笔记本/记忆。
  { key: 'engineerings', label: '工程', icon: <AppstoreOutlined /> }, // REQ-618-36a1/M426-36a1：Appstore（四格场景矩阵=工作台隐喻，与 ProjectOutlined=项目区分）
  { key: 'ontology', label: '本体', icon: <ApartmentOutlined /> },
  { key: 'knowledge', label: '知识库', icon: <DatabaseOutlined /> },
  { key: 'skills', label: '技能', icon: <ThunderboltOutlined /> },
]

const COLLAPSE_KEY = 'eino.globalnav.collapsed'

/**
 * REQ-638-cf06/M446-cf06「等你」聚合入口（124 号 §4.5：侧栏常驻总数，入口不放设置页）：
 * 各工程 task_waiting_count 求和（GET /api/engineerings 计数尾列，15s 轻轮询——单用户开销可忽略；
 * dataVersion 变化即拉——任务确认/取消后即时消减）。点击进入工程页并套 status=waiting 筛选
 * （eino.eng.waiting=1 由 EngineeringPage 消费）。总数为 0 不渲染（不占导航位）。
 */
function WaitingEntry({ collapsed }: { collapsed: boolean }) {
  const { setPage, dataVersion } = useUI()
  const [total, setTotal] = useState(0)
  useEffect(() => {
    let alive = true
    const load = () => api.listEngineerings().then((ws) => {
      if (alive) setTotal((ws ?? []).reduce((n, w) => n + (w.task_waiting_count ?? 0), 0))
    }).catch(() => {})
    load()
    const t = setInterval(load, 15000)
    return () => { alive = false; clearInterval(t) }
  }, [dataVersion])
  if (total <= 0) return null
  const go = () => {
    try { sessionStorage.setItem('eino.eng.waiting', '1') } catch { /* 静默 */ }
    setPage('engineerings')
    window.dispatchEvent(new CustomEvent('eino:goto.engineering'))
  }
  const btn = (
    <button
      type="button"
      className="gn-item"
      aria-label={`等你处理的任务 ${total} 个`}
      data-testid="eng-waiting-entry"
      onClick={go}
    >
      <span className="gn-item-icon" style={{ position: 'relative' }}>
        ⏳
        {!collapsed && (
          <span style={{ marginLeft: 6, fontSize: 'var(--oa-fs-caption)', color: 'var(--oa-warn)', fontWeight: 600 }}>{total} 等你</span>
        )}
      </span>
    </button>
  )
  return collapsed ? <Tooltip title={`等你处理的任务 ${total} 个`} placement="right">{btn}</Tooltip> : btn
}

/** 品牌标记（多智能体联结点，内联 SVG 非 emoji；TopNav 同源迁入） */
function BrandMark() {
  return (
    <span className="brand-mark" aria-hidden="true">
      <svg viewBox="0 0 24 24" width="18" height="18" fill="none" aria-hidden="true">
        <path d="M12 6.6 6.4 15.5M12 6.6l5.6 8.9M7.4 16.2h9.2" stroke="currentColor" strokeWidth="1.7" strokeLinecap="round" />
        <circle cx="12" cy="5.2" r="2.5" fill="currentColor" />
        <circle cx="5.6" cy="16.6" r="2.2" fill="currentColor" opacity="0.86" />
        <circle cx="18.4" cy="16.6" r="2.2" fill="currentColor" opacity="0.86" />
      </svg>
    </span>
  )
}

/** REQ-240⑥：明暗主题切换（左栏底部工具区）。 */
function ThemeToggle({ collapsed }: { collapsed: boolean }) {
  const [t, setT] = useState(readTheme)
  useEffect(() => {
    const sync = () => setT(readTheme())
    window.addEventListener(THEME_EVENT, sync)
    return () => window.removeEventListener(THEME_EVENT, sync)
  }, [])
  const dark = t === 'dark'
  // 125 号 §5.7（REQ-645）：快捷钮只承担明暗一键切换，标签写「切换深色 / 切换浅色」；
  // 完整外观（风格 + 明暗）在设置页「外观」分区。
  const label = dark ? '切换浅色' : '切换深色'
  const btn = (
    <button
      type="button"
      className="gn-item gn-foot-btn"
      aria-label={label}
      onClick={toggleTheme}
    >
      <span className="gn-item-icon">{dark ? <SunOutlined /> : <MoonOutlined />}</span>
      {!collapsed && <span className="gn-item-text">{label}</span>}
    </button>
  )
  // 评审修正：收起态提示单源走 Tooltip（原生 title 会与 Tooltip 叠出双提示，foot 三钮一致）
  return collapsed ? <Tooltip title={label} placement="right">{btn}</Tooltip> : btn
}

export default function GlobalNav() {
  const { page, setPage } = useUI()
  // 收起态记忆（用户偏好）；窄窗强制收起为 transient（不写 localStorage）
  const [prefCollapsed, setPrefCollapsed] = useState(() => localStorage.getItem(COLLAPSE_KEY) === '1')
  const [narrow, setNarrow] = useState(() => window.innerWidth < 1080)

  useEffect(() => {
    const mq = window.matchMedia('(max-width: 1080px)')
    const sync = () => setNarrow(mq.matches)
    sync()
    mq.addEventListener('change', sync)
    return () => mq.removeEventListener('change', sync)
  }, [])

  const collapsed = prefCollapsed || narrow
  const toggle = () => {
    setPrefCollapsed((v) => {
      localStorage.setItem(COLLAPSE_KEY, v ? '0' : '1')
      return !v
    })
  }

  return (
    <aside
      className={`global-nav${collapsed ? ' collapsed' : ''}`}
      aria-label="全局导航"
      data-testid="global-nav"
      data-collapsed={collapsed ? '1' : '0'}
    >
      {/* 界面瘦身：词标/副标题退役，品牌区只留图标 + 收起钮（模块语义由页面首屏承载） */}
      <div className="gn-brand">
        <BrandMark />
        {/* REQ-326 迭代：收起钮自「导航区满宽行」收编为品牌行右侧轻量图标钮（低对比 hover 显现，
            桌面惯例——框架操作不占导航项位）；收起态顶部同位展开钮（rail 首位，Tooltip 承载语义） */}
        {!narrow &&
          (collapsed ? (
            <Tooltip title="展开导航" placement="right" mouseEnterDelay={0.3}>
              <button type="button" className="gn-fold-btn" aria-label="展开导航" onClick={toggle}>
                <MenuUnfoldOutlined />
              </button>
            </Tooltip>
          ) : (
            <Tooltip title="收起导航" placement="top" mouseEnterDelay={0.3}>
              <button type="button" className="gn-fold-btn" aria-label="收起导航" onClick={toggle}>
                <MenuFoldOutlined />
              </button>
            </Tooltip>
          ))}
      </div>

      <nav className="gn-nav" aria-label="主导航">
        {PAGES.map((p) => {
          const active = page === p.key
          const btn = (
            <button
              type="button"
              className={`gn-item${active ? ' active' : ''}`}
              aria-current={active ? 'page' : undefined}
              data-page={p.key}
              onClick={() => setPage(p.key)}
            >
              <span className="gn-item-icon">{p.icon}</span>
              {!collapsed && (
                <span className="gn-item-text">
                  <span className="gn-item-label">{p.label}</span>
                </span>
              )}
            </button>
          )
          return (
            <Tooltip key={p.key} title={collapsed ? p.label : undefined} placement="right" mouseEnterDelay={0.3}>
              {btn}
            </Tooltip>
          )
        })}
      </nav>

      <div className="gn-foot">
        {/* REQ-638-cf06「等你」聚合入口（总数>0 才出现；点击进工程页并套 waiting 筛选） */}
        <WaitingEntry collapsed={collapsed} />
        <ThemeToggle collapsed={collapsed} />
        {/* 界面瘦身：平台知识（低频阅读入口）自主导航组移入底部工具区，设置上方同组；
            Tooltip/aria 语义沿原导航项不变（收起态 Tooltip 右置、data-page/aria-current 保留） */}
        {(() => {
          const active = page === 'reference'
          const btn = (
            <button
              type="button"
              className={`gn-item${active ? ' active' : ''}`}
              aria-label="平台知识"
              aria-current={active ? 'page' : undefined}
              data-page="reference"
              onClick={() => setPage('reference')}
            >
              <span className="gn-item-icon">{<BookOutlined />}</span>
              {!collapsed && <span className="gn-item-text">平台知识</span>}
            </button>
          )
          return collapsed ? (
            <Tooltip title="平台知识" placement="right">{btn}</Tooltip>
          ) : (
            btn
          )
        })()}
        {(() => {
          const active = page === 'settings'
          const btn = (
            <button
              type="button"
              className={`gn-item${active ? ' active' : ''}`}
              aria-label="设置"
              aria-current={active ? 'page' : undefined}
              data-page="settings"
              onClick={() => setPage('settings')}
            >
              <span className="gn-item-icon">{<SettingOutlined />}</span>
              {!collapsed && <span className="gn-item-text">设置</span>}
            </button>
          )
          return collapsed ? (
            <Tooltip title="设置（模型管理等）" placement="right">{btn}</Tooltip>
          ) : (
            btn
          )
        })()}
      </div>
    </aside>
  )
}
